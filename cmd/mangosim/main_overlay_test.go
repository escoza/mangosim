package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goflags"
)

// The module under test with an entry whose structural check passes is
// overlaid in place through -overlay: mangosim env says so on stderr on
// every run, mangosim build warns, mangosim exec prints it in its summary
// and its reports name it, and a file of the module never changes.

const (
	mainovPath = "example.com/mainov"
	// mainovApplied is the overlay of the fixture as mangosim env and
	// mangosim build name it (after "compat overlay on "), mainovFiles as
	// mangosim exec and its reports do (after "main module overlay: ").
	mainovApplied = "main module example.com/mainov (matched v1.0.0; disk unchanged): retag lock_unix.go, retag unix_test.go"
	mainovFiles   = "example.com/mainov (matched v1.0.0; disk unchanged): retag lock_unix.go, retag unix_test.go"
)

// mainovFixture writes the module example.com/mainov in a new directory: a
// package whose Unix files wrongly build for wasip1 (lock_unix.go,
// unix_test.go) next to the files that are wasip1's (lock_other.go,
// other_test.go), so that without the overlay the build fails on a
// redeclaration, and registers, until the test ends, the entry that retags
// the two Unix files. It returns the directory.
func mainovFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":        "module " + mainovPath + "\n\ngo 1.24\n",
		"lock.go":       "package mainov\n\nfunc Lock() int { return newLock() }\n",
		"lock_unix.go":  "//go:build !windows\n\npackage mainov\n\nfunc newLock() int { return 1 }\n",
		"lock_other.go": "//go:build windows || wasip1\n\npackage mainov\n\nfunc newLock() int { return 1 }\n",
		"lock_test.go":  "package mainov\n\nimport \"testing\"\n\nfunc TestLock(t *testing.T) {\n\tif Lock() != 1 {\n\t\tt.Fatal(\"lock\")\n\t}\n}\n",
		"unix_test.go":  "//go:build !windows\n\npackage mainov\n\nfunc unixHelper() int { return 1 }\n",
		"other_test.go": "//go:build windows || wasip1\n\npackage mainov\n\nfunc unixHelper() int { return 1 }\n",
		// a failing test: a failing seed writes a trace, a passing one none
		"fail_test.go": "package mainov\n\nimport \"testing\"\n\nfunc TestLockFail(t *testing.T) { t.Fatal(\"boom\") }\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := compat.Modules
	t.Cleanup(func() { compat.Modules = saved })
	compat.Modules = append(slices.Clone(saved), compat.Module{
		Path: mainovPath, Version: "v1.0.0",
		Retag: map[string]compat.Retag{
			"lock_unix.go": {SHA256: fileSHA(t, filepath.Join(dir, "lock_unix.go")), Line: "//go:build !windows"},
			"unix_test.go": {SHA256: fileSHA(t, filepath.Join(dir, "unix_test.go")), Line: "//go:build !windows", Test: true},
		},
		Kind: "retag", Note: "test entry", Census: []string{"example/mainov"},
	})
	return dir
}

// envMainOverlay runs mangosim env (-std none) in dir and returns its
// stdout, its stderr and the -overlay of its GOFLAGS ("" when none).
func envMainOverlay(t *testing.T, dir string) (so, se, overlay string) {
	t.Helper()
	rc, so, se := runEnv(t, dir, "-std", "none")
	if rc != 0 {
		t.Fatalf("mangosim env: exit %d\n%s%s", rc, so, se)
	}
	overlay, _ = goflags.Value(envVars(t, so)["GOFLAGS"], "overlay")
	return so, se, overlay
}

// TestEnvMainOverlayOutput: mangosim env applies the overlay to the module
// under test, says so on stderr on the first run and on the cached one, and
// leaves no .mangosim in the module (nothing else was overlaid: there is no
// modfile). Without compat the package does not build for wasip1.
func TestEnvMainOverlayOutput(t *testing.T) {
	offlineEnv(t)
	bin := buildMangosim(t)
	dir := mainovFixture(t)
	rc, none, _ := runEnv(t, dir, "-std", "none", "-compat", "none")
	if rc != 0 {
		t.Fatalf("-compat none: exit %d\n%s", rc, none)
	}
	out, ok := evalGoTest(t, dir, none, bin, t.TempDir(), "-run", "TestLock$", ".")
	if ok || !strings.Contains(out, "redeclared in this block") {
		t.Fatalf("-compat none: want the build to fail on the redeclaration:\n%s", out)
	}
	so, se, overlay := envMainOverlay(t, dir)
	want := "# mangosim env: compat overlay on " + mainovApplied + "\n"
	if !strings.Contains(se, want) || strings.Contains(se, "skipped") {
		t.Errorf("stderr:\n%s\nwant %q", se, want)
	}
	if gf := envVars(t, so)["GOFLAGS"]; overlay == "" || !filepath.IsAbs(overlay) || strings.Contains(gf, "-modfile=") || !strings.HasPrefix(gf, "-mod=mod ") {
		t.Errorf("GOFLAGS = %q: the caller's -mod=mod first and one -overlay of ours, no -modfile", gf)
	}
	if _, err := os.Stat(filepath.Join(dir, compatSubdir)); err == nil {
		t.Errorf("%s left in the module: the overlay of the module under test alone has no module copies", compatSubdir)
	}
	var src struct {
		Applied     []string            `json:"applied"`
		MangosimMod string              `json:"mangosim_mod"`
		MainOverlay *compat.MainOverlay `json:"main_overlay"`
		MainSkipped *compat.Skipped     `json:"main_skipped"`
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(overlay), "source.json"))
	if err != nil || json.Unmarshal(b, &src) != nil {
		t.Fatalf("source.json: %v\n%s", err, b)
	}
	mo := src.MainOverlay
	if mo == nil || mo.Path != mainovPath || mo.Matched != "v1.0.0" || len(mo.Files) != 2 || len(mo.Pins) != 2 || src.MangosimMod != "" || src.MainSkipped != nil || len(src.Applied) != 1 || src.Applied[0] != mainovPath+"@v1.0.0" {
		t.Errorf("source.json: %s", b)
	}
	if mo != nil && compat.FormatOverlayFiles(mo.Files) != "retag lock_unix.go, retag unix_test.go" {
		t.Errorf("source.json main_overlay files: %v", mo.Files)
	}
	out, ok = evalGoTest(t, dir, so, bin, t.TempDir(), "-v", "-run", "TestLock$", ".")
	if !ok || !strings.Contains(out, "--- PASS: TestLock") {
		t.Fatalf("with compat: want the package to pass:\n%s", out)
	}
	// the cached run says the same
	so2, se2, overlay2 := envMainOverlay(t, dir)
	if so2 != so || se2 != se || overlay2 != overlay {
		t.Errorf("second mangosim env differs:\n%s%s\n---\n%s%s", so2, se2, so, se)
	}
	if _, err := os.Stat(filepath.Join(dir, compatSubdir)); err == nil {
		t.Errorf("%s left in the module after the second run", compatSubdir)
	}
	// what mangosim check prints too (it calls computeEnv)
	e, err := computeEnv(nil, dir, true, "", compat.Settings{})
	if err != nil || len(e.notes) != 1 || e.notes[0] != "compat overlay on "+mainovApplied {
		t.Errorf("computeEnv: %v, notes %q", err, e.notes)
	}
}

// TestCheckMainOverlayNote: mangosim check, which builds with the environment
// mangosim env gives, says on stderr what the overlay does to the module
// under test, before it builds anything.
func TestCheckMainOverlayNote(t *testing.T) {
	offlineEnv(t)
	dir := mainovFixture(t)
	t.Chdir(dir)
	var so, se bytes.Buffer
	rc := checkCmd(nil, &so, &se)
	t.Logf("mangosim check: exit %d\n%s%s", rc, so.String(), se.String())
	if want := "# mangosim env: compat overlay on " + mainovApplied + "\n"; !strings.Contains(se.String(), want) {
		t.Errorf("exit %d, stderr %q: want %q", rc, se.String(), want)
	}
	if rc != 0 {
		t.Errorf("mangosim check: exit %d\n%s%s", rc, so.String(), se.String())
	}
}

// TestEnvMainOverlaySkipOutput: a pinned file edited, mangosim env applies
// nothing, says why on stderr (twice: a refusal is not cached), and the
// package fails as it does without compat.
func TestEnvMainOverlaySkipOutput(t *testing.T) {
	offlineEnv(t)
	bin := buildMangosim(t)
	dir := mainovFixture(t)
	appendToFile(t, filepath.Join(dir, "lock_unix.go"), "// edited\n")
	for i := 0; i < 2; i++ {
		so, se, overlay := envMainOverlay(t, dir)
		want := "# mangosim env: compat overlay skipped for main module example.com/mainov (supported: v1.0.0): v1.0.0: retag lock_unix.go sha256 mismatch (have " + fileSHA(t, filepath.Join(dir, "lock_unix.go")) + ", want " + sha256Hex([]byte("//go:build !windows\n\npackage mainov\n\nfunc newLock() int { return 1 }\n")) + ")\n"
		if !strings.Contains(se, want) || strings.Contains(se, "compat overlay on") {
			t.Errorf("run %d, stderr:\n%s\nwant %q", i, se, want)
		}
		if overlay != "" || strings.Contains(envVars(t, so)["GOFLAGS"], "-overlay=") {
			t.Errorf("run %d: an overlay %q was applied", i, overlay)
		}
		if i == 0 {
			out, ok := evalGoTest(t, dir, so, bin, t.TempDir(), "-run", "TestLock$", ".")
			if ok || !strings.Contains(out, "redeclared in this block") {
				t.Errorf("want the build to fail as without compat:\n%s", out)
			}
		}
	}
}

// TestEnvMainOverlayCacheInvalidation: go.mod does not change when a pinned
// file of the module under test is edited, so mangosim env's key reads the
// file: the edit is another overlay (none), and restoring the file is the
// first one again.
func TestEnvMainOverlayCacheInvalidation(t *testing.T) {
	offlineEnv(t)
	dir := mainovFixture(t)
	p := filepath.Join(dir, "lock_unix.go")
	orig, _ := os.ReadFile(p)
	_, se1, overlay1 := envMainOverlay(t, dir)
	if _, se2, overlay2 := envMainOverlay(t, dir); se2 != se1 || overlay2 != overlay1 {
		t.Fatalf("the same module gives another overlay:\n%s\n%s", se1, se2)
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("// x\n")
	f.Close()
	if _, se, overlay := envMainOverlay(t, dir); overlay != "" || overlay == overlay1 || !strings.Contains(se, "# mangosim env: compat overlay skipped for main module "+mainovPath+" (supported: v1.0.0): v1.0.0: retag lock_unix.go sha256 mismatch") {
		t.Errorf("after the edit: overlay %q (was %q)\n%s", overlay, overlay1, se)
	}
	// the skip is not cached under the old key either: a file that is back
	// to its bytes is the first overlay again
	os.WriteFile(p, orig, 0o644)
	if _, se, overlay := envMainOverlay(t, dir); overlay != overlay1 || !strings.Contains(se, "# mangosim env: compat overlay on "+mainovApplied) {
		t.Errorf("restored: overlay %q, want %q\n%s", overlay, overlay1, se)
	}
	// the pinned test file is read too; a file the check does not read is not the key's
	appendToFile(t, filepath.Join(dir, "other_test.go"), "// x\n")
	if _, _, overlay := envMainOverlay(t, dir); overlay != overlay1 {
		t.Errorf("a file the check does not read: the overlay moved from %q to %q", overlay1, overlay)
	}
	appendToFile(t, filepath.Join(dir, "unix_test.go"), "// x\n")
	if _, _, overlay := envMainOverlay(t, dir); overlay == overlay1 {
		t.Errorf("the pinned test file edited: the overlay is still %q", overlay)
	}
}

// TestBuildMainOverlayWarn: mangosim build says on stderr what it overlays
// on the module under test, and builds; with the check failing it says why,
// and the diagnosis names the module and the reason.
func TestBuildMainOverlayWarn(t *testing.T) {
	dir := mainovFixture(t)
	t.Chdir(dir)
	if rc, so, se := runBuild(t, "./..."); rc != 0 || !strings.Contains(so, "builds for GOOS=wasip1") || !strings.Contains(se, "mangosim build: compat: overlay on "+mainovApplied+"\n") || strings.Contains(se, "skipped") {
		t.Errorf("rc=%d\n%s%s", rc, so, se)
	}
	if _, err := os.Stat(filepath.Join(dir, compatSubdir)); err == nil {
		t.Errorf("%s left in the module by mangosim build", compatSubdir)
	}
	appendToFile(t, filepath.Join(dir, "lock_unix.go"), "// edited\n")
	rc, so, se := runBuild(t, "./...")
	want := "compat: overlay skipped for main module " + mainovPath
	if rc != 1 || !strings.Contains(se, "mangosim build: "+want+" (supported: v1.0.0): v1.0.0: retag lock_unix.go sha256 mismatch") || strings.Contains(se, "overlay on main module") {
		t.Errorf("rc=%d\n%s%s", rc, so, se)
	}
	if !strings.Contains(so, "compat: "+mainovPath+" is the module being built; its overlay entries (v1.0.0) did not match: v1.0.0: retag lock_unix.go sha256 mismatch") {
		t.Errorf("the diagnosis does not name the module and the reason:\n%s", so)
	}
}

// TestExecMainOverlayReport: after eval "$(mangosim env)", go test -exec
// 'mangosim exec' passes; the summary's line right after the package's, the
// trace header, report.md and report.json name the overlay and its files,
// with compat "none" (no dependency was overlaid), and the module's files
// are as they were. A pinned file edited after the eval makes the env
// stale: exec warns naming the file, and report.json says compat_stale.
func TestExecMainOverlayReport(t *testing.T) {
	offlineEnv(t)
	bin := buildMangosim(t)
	dir := mainovFixture(t)
	before := dirSHA256(t, dir)
	so, _, _ := envMainOverlay(t, dir)
	out := t.TempDir()
	got, ok := evalGoTest(t, dir, so, bin, out, "-v", "-run", "TestLock", ".") // TestLock passes, TestLockFail fails: its seed writes a trace
	if ok || !strings.Contains(got, "--- PASS: TestLock") || !strings.Contains(got, "--- FAIL: TestLockFail") {
		t.Fatalf("with compat: want TestLock to pass and TestLockFail to fail:\n%s", got)
	}
	lines := strings.Split(got, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "mangosim exec: "+mainovPath+": 2 tests x seeds") })
	if i < 0 || i+1 >= len(lines) || lines[i+1] != "mangosim exec: main module overlay: "+mainovFiles {
		t.Errorf("the line after the package's summary is not the overlay's:\n%s", got)
	}
	pkgOut := execPkgOut(t, out, dir)
	md, err := os.ReadFile(filepath.Join(pkgOut, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "compat overlay: none\n\nmain module overlay: "+mainovFiles+"\n\n") {
		t.Errorf("report.md:\n%s", md)
	}
	var rep struct {
		Compat      string           `json:"compat"`
		CompatStale bool             `json:"compat_stale"`
		MainOverlay *execMainOverlay `json:"main_overlay"`
	}
	b, err := os.ReadFile(filepath.Join(pkgOut, "report.json"))
	if err != nil || json.Unmarshal(b, &rep) != nil {
		t.Fatalf("report.json: %v\n%s", err, b)
	}
	if rep.Compat != "none" || rep.CompatStale || rep.MainOverlay == nil || rep.MainOverlay.Path != mainovPath || rep.MainOverlay.Matched != "v1.0.0" || strings.Join(rep.MainOverlay.Files, "|") != "retag lock_unix.go|retag unix_test.go" {
		t.Errorf("report.json: %s", b)
	}
	if !strings.Contains(string(b), `"main_overlay": {`) {
		t.Errorf("report.json lacks the main_overlay object:\n%s", b)
	}
	tb, err := os.ReadFile(filepath.Join(pkgOut, "TestLockFail", "1", "trace.txt"))
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(tb, host.TraceForView)
	if err != nil || h.Exec["compat"] != "none" || h.Exec["main_overlay"] != mainovPath+" (v1.0.0): retag lock_unix.go, retag unix_test.go" {
		t.Errorf("trace header exec %v (%v)", h.Exec, err)
	}
	after := dirSHA256(t, dir)
	if len(after) != len(before) {
		t.Errorf("files of the module: %d before, %d after", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed on disk", k)
		}
	}

	// the stale env: a pinned file edited after the eval
	p := filepath.Join(dir, "lock_unix.go")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("// x\n")
	f.Close()
	out = t.TempDir()
	got, ok = evalGoTest(t, dir, so, bin, out, "-v", "-run", "TestLock", ".") // TestLockFail fails here too
	if ok || !strings.Contains(got, "--- PASS: TestLock") {
		t.Fatalf("the stale shell's go test:\n%s", got)
	}
	if w := `mangosim exec: warning: mangosim env is stale (lock_unix.go changed since eval); rerun eval "$(mangosim env)"`; !strings.Contains(got, w) {
		t.Errorf("no stale warning naming the file; want %q:\n%s", w, got)
	}
	b, _ = os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	rep.MainOverlay = nil
	if json.Unmarshal(b, &rep) != nil || !rep.CompatStale || rep.MainOverlay == nil {
		t.Errorf("stale report.json: %s", b)
	}
	md, _ = os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.md"))
	if !strings.Contains(string(md), "mangosim env that built this test binary is stale") || !strings.Contains(string(md), "main module overlay: "+mainovFiles+"\n") {
		t.Errorf("stale report.md:\n%s", md)
	}
}

// TestExecMainOverlayWithDependency: the module under test overlaid and a
// dependency with an entry overlaid too, as a copy (mangosim env writes a
// modfile). The root package links none of that dependency, so its test
// binary's build info shows no compat; its run still names the overlay of
// its own module in the summary and in report.json, with compat "none".
func TestExecMainOverlayWithDependency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module requiring x/sys and runs go test -exec")
	}
	offlineEnv(t)
	ver := xsysEnvVersion(t)
	bin := buildMangosim(t)
	dir := mainovFixture(t)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+mainovPath+"\n\ngo 1.24\n\nrequire golang.org/x/sys "+ver+"\n"), 0o644)
	dep := filepath.Join(dir, "dep") // the only package that needs the dependency; not built here
	if err := os.MkdirAll(dep, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dep, "dep.go"), []byte("package dep\n\nimport _ \"golang.org/x/sys/unix\"\n"), 0o644)
	so, se, overlay := envMainOverlay(t, dir)
	if gf := envVars(t, so)["GOFLAGS"]; overlay == "" || !strings.Contains(gf, "-modfile=") {
		t.Fatalf("no copy of the dependency was written (no -modfile): GOFLAGS %q\n%s", gf, se)
	}
	if !strings.Contains(se, "# mangosim env: compat overlay on "+mainovApplied+"\n") {
		t.Errorf("stderr:\n%s", se)
	}
	out := t.TempDir()
	got, ok := evalGoTest(t, dir, so, bin, out, "-v", "-run", "TestLock$", ".")
	if !ok || !strings.Contains(got, "--- PASS: TestLock") {
		t.Fatalf("with compat: want the package to pass:\n%s", got)
	}
	if !strings.Contains(got, "mangosim exec: main module overlay: "+mainovFiles+"\n") {
		t.Errorf("the summary does not name the overlay of the module under test:\n%s", got)
	}
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	var rep struct {
		Compat      string           `json:"compat"`
		MainOverlay *execMainOverlay `json:"main_overlay"`
	}
	if err != nil || json.Unmarshal(b, &rep) != nil || rep.Compat != "none" || rep.MainOverlay == nil || strings.Join(rep.MainOverlay.Files, "|") != "retag lock_unix.go|retag unix_test.go" {
		t.Errorf("report.json: %v\n%s", err, b)
	}
}

// appendToFile adds s to the end of the file p.
func appendToFile(t *testing.T, p, s string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// dirSHA256 is the sha256 of every regular file under dir, by slash path.
func dirSHA256(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out[filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(p, dir), string(filepath.Separator)))] = fileSHA(t, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
