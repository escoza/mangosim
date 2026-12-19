package main

// The module root mount (execMountModule): a -trimpath binary runs with its
// module root at execModuleDir and its package at execModuleDir/<pkgRel>, so
// a test reads a file beside its package or in a sibling one. A module over
// execMountMax falls back to the package snapshot with a warning. The
// fixture is testdata/exec/module (its own go.mod, the packages a and b
// beside it, and testdata/ in the module root), the gap-B shape: a fixture
// beside the source file, and a file outside the package directory.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// moduleMountSHA is the module-scope mount hash of testdata/exec/module as
// this directory records it, with testZoneZip as the mounted database: a
// literal, so a change in the hash function, the module walk order or the
// module skip set fails here, not only as a diff between two runs of the
// same code. Recompute with TestExecModuleMountHash's log line.
const moduleMountSHA = "4cfea92dbd6f0780cf8f397e394c23fa39970167e65ac5487c701aadec042fbf"

// modFixtureDir is the module fixture, relative to testWd: its own go.mod is
// its module root (execPackage's nearest go.mod), so the mount the tests
// take is the fixture's five files, not the checkout's whole module.
const modFixtureDir = "testdata/exec/module"

// modFixturePkg is the fixture package the tests run, and its pkg_rel.
const modFixturePkg = "a"

// copyModuleFixture copies the module fixture into <root>/<sub> (the whole
// module, go.mod included, so the copy's module root is the copy's root) and
// returns the copy's package directory. A test that records or replays from
// a copy never touches the tracked fixture, which other test processes
// replay from at the same time.
func copyModuleFixture(t *testing.T, root, sub string) string {
	t.Helper()
	dst := filepath.Join(root, filepath.FromSlash(sub))
	if err := os.CopyFS(dst, os.DirFS(filepath.Join(testWd, modFixtureDir))); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dst, modFixturePkg)
}

// execModuleGuestPath is where the guest sees a package at module-relative
// path rel when the module root is mounted (execMountModule): PWD, guest_dir
// and every guest path of the mount below the package.
func execModuleGuestPath(rel string) string {
	return filepath.Join(execModuleDir, filepath.FromSlash(rel))
}

// recordModuleFixture builds the fixture package in checkout A with
// -trimpath, runs TestModuleFails/1 there, and returns A's package
// directory, the trace file with its parsed header and body.
func recordModuleFixture(t *testing.T, base string) (pkgDir, trace string, h host.Header, body []byte) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	pkgDir = copyModuleFixture(t, base, "checkoutA")
	wasm := buildTestWasm(t, pkgDir, "-trimpath")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
	t.Chdir(pkgDir)
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestModuleFails$"}, func(k string) string { return env[k] }, &so, &se)
	if rc != 1 {
		t.Fatalf("recording: exit %d, want 1\n%s%s", rc, so.String(), se.String())
	}
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], pkgDir), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("recording: report %+v has no trace", rep.Tests)
	}
	trace = rep.Tests[0].Seeds[0].Trace
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err = host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return pkgDir, trace, h, body
}

// TestExecModuleMount: the fixture's test reads ../testdata/shared.txt and
// ../b/file.txt, outside its package directory, and passes under mangosim
// exec: the module root is on the simulated disk, for a -trimpath binary at
// execModuleDir with PWD execModuleDir/a and the header mount=module, for
// any other at its real path with the package directory as PWD and no
// guest_dir.
func TestExecModuleMount(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	pkg := filepath.Join(testWd, modFixtureDir, modFixturePkg)
	t.Run("trimpath", func(t *testing.T) {
		wasm := buildTestWasm(t, pkg, "-trimpath")
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
		rc, so, rep := runExec(t, pkg, wasm, env, "-test.run=^TestModuleReads$", "-test.v")
		if rc != 0 {
			t.Fatalf("exit %d, want 0: both reads work under the module mount\n%s", rc, so)
		}
		wantGuest := execModuleGuestPath(modFixturePkg)
		for _, want := range []string{`shared "shared fixture`, `bfile "fixture of the sibling package`, `pwd "` + wantGuest + `"`} {
			if !strings.Contains(so, want) {
				t.Errorf("stdout lacks %q:\n%s", want, so)
			}
		}
		if rep.GuestDir != wantGuest {
			t.Errorf("report guest dir = %q, want %q", rep.GuestDir, wantGuest)
		}
		// A passing run writes no trace, so the header comes from the
		// fixture's failing one (its deliberate Errorf follows both reads,
		// so reaching it shows they worked).
		env2 := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
		rc2, so2, rep2 := runExec(t, pkg, wasm, env2, "-test.run=^TestModuleFails$", "-test.v")
		if rc2 != 1 || !strings.Contains(so2, "fails on purpose") {
			t.Fatalf("the failing run: exit %d, want 1 with its own failure\n%s", rc2, so2)
		}
		h := traceHeaderOf(t, rep2)
		if h.Exec["mount"] != execMountModule.headerVal() {
			t.Errorf("header mount = %q, want %q: %v", h.Exec["mount"], execMountModule.headerVal(), h.Exec)
		}
		if h.Exec["guest_dir"] != wantGuest || h.Exec["pkg_rel"] != modFixturePkg || h.Exec["pkg"] != "example.com/modmount/a" {
			t.Errorf("header pkg/guest_dir = %q/%q, want example.com/modmount/a at %q: %v", h.Exec["pkg"], h.Exec["guest_dir"], wantGuest, h.Exec)
		}
	})

	t.Run("no-trimpath", func(t *testing.T) {
		// A binary without -trimpath mounts the module root at its real
		// path too (the plan's gap B is not a -trimpath gap alone): the
		// reads work, PWD stays the package directory, and the header says
		// mount=module with no guest_dir (the guest's paths are the real
		// ones).
		wasm := buildTestWasm(t, pkg)
		env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
		rc, so, rep := runExec(t, pkg, wasm, env, "-test.run=^TestModuleReads$", "-test.v")
		if rc != 0 {
			t.Fatalf("exit %d, want 0 (the module root is mounted at its real path)\n%s", rc, so)
		}
		for _, want := range []string{`shared "shared fixture`, `bfile "fixture of the sibling package`} {
			if !strings.Contains(so, want) {
				t.Errorf("stdout lacks %q:\n%s", want, so)
			}
		}
		if rep.GuestDir != "" {
			t.Errorf("report guest dir %q for a binary with host paths", rep.GuestDir)
		}
		env2 := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
		rc2, _, rep2 := runExec(t, pkg, wasm, env2, "-test.run=^TestModuleFails$", "-test.v")
		if rc2 != 1 {
			t.Fatalf("the failing run: exit %d, want 1", rc2)
		}
		h := traceHeaderOf(t, rep2)
		if h.Exec["mount"] != execMountModule.headerVal() {
			t.Errorf("header mount = %q, want %q (the module root was mounted): %v", h.Exec["mount"], execMountModule.headerVal(), h.Exec)
		}
		if h.Exec["guest_dir"] != "" {
			t.Errorf("header guest_dir %q for a binary with host paths", h.Exec["guest_dir"])
		}
	})
}

// traceHeaderOf reads the trace of rep's one recorded seed and parses its
// header.
func traceHeaderOf(t *testing.T, rep *execReport) host.Header {
	t.Helper()
	if len(rep.Tests) == 0 || len(rep.Tests[0].Seeds) == 0 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("report %+v has no trace", rep)
	}
	raw, err := os.ReadFile(rep.Tests[0].Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestResolveExecModuleScope: a mount=module header replays from another
// checkout of the module (the recorded one removed), and a header without
// the mount key takes the package branch as before, whatever the mount was.
func TestResolveExecModuleScope(t *testing.T) {
	base := t.TempDir()
	pkgA, trace, h, body := recordModuleFixture(t, base)
	if h.Exec["mount"] != execMountModule.headerVal() {
		t.Fatalf("recorded header mount = %q, want %q: %v", h.Exec["mount"], execMountModule.headerVal(), h.Exec)
	}
	if err := os.RemoveAll(filepath.Dir(pkgA)); err != nil {
		t.Fatal(err)
	}
	replay := func(t *testing.T, hdr host.Header, cwd string) (int, string) {
		t.Helper()
		t.Chdir(cwd)
		var so, se bytes.Buffer
		code := replayExec(trace, hdr, body, "", "", execHostWarn, nil, &so, &se, false)
		return code, so.String() + se.String()
	}
	pkgB := copyModuleFixture(t, base, "elsewhere/much/longer/checkoutB")
	t.Run("checkout B", func(t *testing.T) {
		code, out := replay(t, h, pkgB)
		if code != 1 || !strings.Contains(out, "identical trace") {
			t.Fatalf("replay from B = %d, want 1 (reproduced) with an identical trace:\n%s", code, out)
		}
	})
	t.Run("without the mount key", func(t *testing.T) {
		// The recorded snapshot is the module's; replayed through the package
		// branch the hash cannot match, so the key decides the branch and a
		// dropped one refuses (fail closed), naming what was tried.
		noMount := h
		noMount.Exec = map[string]string{}
		for k, v := range h.Exec {
			noMount.Exec[k] = v
		}
		delete(noMount.Exec, "mount")
		code, out := replay(t, noMount, pkgB)
		if code != 2 || !strings.Contains(out, "changed since the run") {
			t.Fatalf("replay with the mount key dropped = %d, want 2 (the package branch cannot match a module mount):\n%s", code, out)
		}
	})
	t.Run("package-scope header, as before", func(t *testing.T) {
		// A header recorded before the module mount (no mount key, guest_dir
		// the package snapshot) resolves from the package directory alone.
		pkg := copyModuleFixture(t, base, "pkgscope")
		mount, err := snapshotDir(pkg, execVirtualDir, false, pkg, "", "")
		if err != nil {
			t.Fatal(err)
		}
		old := host.Header{Exec: map[string]string{"dir": pkg, "guest_dir": execVirtualDir, "pkg": "example.com/modmount/a", "pkg_rel": modFixturePkg, "mount_sha256": mount.sha}}
		trace := filepath.Join(base, "trace.txt")
		if err := os.WriteFile(trace, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(filepath.Dir(pkg))
		got, _, _, err := resolveExecMount(trace, old, func(string) string { return "" })
		if err != nil {
			t.Fatalf("resolveExecMount of a header without the mount key: %v", err)
		}
		if got != pkg {
			t.Errorf("dir = %q, want the recorded package directory %q", got, pkg)
		}
	})
	t.Run("not the recorded module", func(t *testing.T) {
		// -dir names the package, but under another module (the copy's
		// go.mod rewritten): not the tree the mount was taken from, refused
		// with what was tried. Without -dir this candidate is never offered
		// (execDirCandidates matches the module path first), so -dir is the
		// way to reach this branch.
		other := copyModuleFixture(t, base, "othermod")
		if err := os.WriteFile(filepath.Join(filepath.Dir(other), "go.mod"), []byte("module example.com/other\n\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(t.TempDir())
		var so, se bytes.Buffer
		code := replayExec(trace, h, body, "", other, execHostWarn, nil, &so, &se, false)
		out := so.String() + se.String()
		if code != 2 || !strings.Contains(out, "not the recorded module example.com/modmount") || !strings.Contains(out, "changed since the run") {
			t.Fatalf("replay with -dir in another module = %d, want 2 naming the module:\n%s", code, out)
		}
	})
}

// TestExecMountScopeLimit: a module over execMountMax does not refuse the
// run; it mounts the package directory alone (the guest's PWD is
// execVirtualDir, the header records no mount key) and warns once on stderr.
func TestExecMountScopeLimit(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/bigmod\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "beside.txt"), []byte("outside the package\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// One sparse file big enough that the walk over the module root crosses
	// the limit before it reaches the package: Truncate makes the bytes
	// without writing them, and the walk refuses on the Stat's size before
	// reading any of it.
	big, err := os.Create(filepath.Join(root, "big.dat"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(execMountMax + 1); err != nil {
		t.Fatal(err)
	}
	if err := big.Close(); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(root, "pkg")
	if err := os.Mkdir(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "p_test.go"), []byte("package pkg\n\nimport \"testing\"\n\nfunc TestPass(t *testing.T) {}\n\nfunc TestFails(t *testing.T) { t.Errorf(\"fails, so the run writes a trace\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wasm := buildTestWasm(t, pkg, "-trimpath")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
	t.Chdir(pkg)
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestFails$", "-test.v"}, func(k string) string { return env[k] }, &so, &se)
	s, e := so.String(), se.String()
	if rc != 1 {
		t.Fatalf("exit %d, want 1: over the limit the run mounts the package alone and the fixture's test fails\n%s%s", rc, s, e)
	}
	if n := strings.Count(e, "mangosim exec: warning: the module root "+root+" is over"); n != 1 {
		t.Errorf("%d fallback warnings, want one:\n%s", n, e)
	}
	if !strings.Contains(e, "mounting the package directory") {
		t.Errorf("the fallback warning does not say what was mounted instead:\n%s", e)
	}
	if !strings.Contains(e, "is over 256 MiB") {
		t.Errorf("the fallback warning does not name the limit:\n%s", e)
	}
	// The fallback is the package snapshot: its header records no mount key
	// and its guest_dir is the virtual package directory, so it replays as
	// any trimpath trace recorded before the module mount. (A mutant writing
	// mount=module unconditionally fails here: the replay would take the
	// module branch, snapshot the module root afresh, hit the limit again
	// and refuse a trace that must replay.)
	repb, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], pkg), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(repb, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.GuestDir != execVirtualDir {
		t.Errorf("report guest dir = %q, want %q (the package snapshot)", rep.GuestDir, execVirtualDir)
	}
	h := traceHeaderOf(t, &rep)
	if _, ok := h.Exec["mount"]; ok {
		t.Errorf("fallback header records mount %q; want no key (a package snapshot): %v", h.Exec["mount"], h.Exec)
	}
	if h.Exec["guest_dir"] != execVirtualDir {
		t.Errorf("fallback header guest_dir = %q, want %q", h.Exec["guest_dir"], execVirtualDir)
	}
	// And that trace replays: the recorded directory is the package
	// directory, its package-scope snapshot is the recorded mount, and the
	// failure reproduces identically.
	if _, err := os.Stat(h.Exec["dir"]); err != nil {
		t.Fatalf("the recorded directory %s is gone: %v", h.Exec["dir"], err)
	}
	t.Chdir(h.Exec["dir"])
	// And that trace replays: the recorded directory is the package
	// directory, its package-scope snapshot is the recorded mount, and the
	// failure reproduces identically.
	raw, err := os.ReadFile(rep.Tests[0].Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.Exec["mount"]; ok {
		t.Errorf("fallback trace header records mount %q; want no key: %v", h.Exec["mount"], h.Exec)
	}
	if h.Exec["guest_dir"] != execVirtualDir {
		t.Errorf("fallback trace header guest_dir = %q, want %q", h.Exec["guest_dir"], execVirtualDir)
	}
	t.Chdir(h.Exec["dir"])
	var so2, se2 bytes.Buffer
	if rc2 := replayExec(rep.Tests[0].Seeds[0].Trace, h, body, "", "", execHostWarn, nil, &so2, &se2, false); rc2 != 1 || !strings.Contains(so2.String(), "identical trace") {
		t.Fatalf("replay of the fallback trace = %d, want 1 with an identical trace\nstdout=%q\nstderr=%q", rc2, so2.String(), se2.String())
	}
}

// TestExecOutInsideModule: with the module root mounted, MANGOSIM_OUT inside
// the module root is refused (the run's own traces would sit on the
// simulated disk), while the default, under the module root's mangosim-out,
// is accepted; and the package-scope check is as before.
func TestExecOutInsideModule(t *testing.T) {
	mod := t.TempDir()
	pkg := filepath.Join(mod, "sub")
	if err := os.Mkdir(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := execOutDir(filepath.Join(mod, "inside"), mod, pkg, "x", true)
	if err == nil || !strings.Contains(err.Error(), "is inside the module root "+mod) {
		t.Fatalf("execOutDir inside the module root: %v; want the module-root refusal", err)
	}
	if _, err := execOutDir(filepath.Join(mod, "mangosim-out", "exec"), mod, pkg, "x", true); err != nil {
		t.Errorf("the module root's mangosim-out/exec is refused too: %v", err)
	}
	// The node_modules skip covers the out dir too: not on the disk, so it
	// does not change the next mount.
	if _, err := execOutDir(filepath.Join(mod, "node_modules", "x"), mod, pkg, "x", true); err != nil {
		t.Errorf("an out dir under node_modules: %v; want it accepted (not on the disk)", err)
	}
	// The widening, one row apart: a directory beside the package is inside
	// the module root (refused at module scope) and outside the package
	// directory (accepted at package scope, as before the module mount).
	if _, err := execOutDir(filepath.Join(mod, "beside"), mod, pkg, "x", false); err != nil {
		t.Errorf("execOutDir beside a package-scope run: %v; want it accepted (outside the package directory)", err)
	}
	if _, err := execOutDir(filepath.Join(mod, "beside"), mod, pkg, "x", true); err == nil || !strings.Contains(err.Error(), "is inside the module root") {
		t.Errorf("execOutDir beside a module-scope run: %v; want the module-root refusal", err)
	}
}

// TestExecOutBesideModuleE2E: the real run refuses MANGOSIM_OUT beside the
// package of a module before anything runs, with exit 2 and the module-root
// refusal (the call-site boolean in execPrepare, killed by this row: with it
// flipped the run would write its traces into the mounted tree and every
// later run's replay would be refused).
func TestExecOutBesideModuleE2E(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	pkg := copyModuleFixture(t, t.TempDir(), "checkout")
	wasm := buildTestWasm(t, pkg, "-trimpath")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": filepath.Join(filepath.Dir(pkg), "beside")}
	t.Chdir(pkg)
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestModuleFails$"}, func(k string) string { return env[k] }, &so, &se)
	if rc != 2 || !strings.Contains(se.String(), "is inside the module root") {
		t.Fatalf("exit %d, want 2 with the module-root refusal\nstdout=%q\nstderr=%q", rc, so.String(), se.String())
	}
	if _, err := os.Stat(env["MANGOSIM_OUT"]); err == nil {
		t.Errorf("%s was written", env["MANGOSIM_OUT"])
	}
}

// TestExecModuleMountHash pins the mount hash of a fixture-local module's
// module mount. The goldens mask mount_sha256 of checkout-wide mounts
// (goldenRules' exec-mount-sha, report's $MOUNT_SHA256) because a package of
// the checkout mounts the whole module, which every edit moves; this is the
// pin that the hash still covers guest path, kind, size and data in walk
// order, taken over testdata/exec/module, whose own go.mod makes it its
// module root.
func TestExecModuleMountHash(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	zone := filepath.Join(t.TempDir(), "zone.zip")
	if err := os.WriteFile(zone, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(testWd, modFixtureDir, modFixturePkg)
	mod := filepath.Dir(pkg)
	want, err := snapshotDir(mod, execModuleDir, true, pkg, zone, execVirtualZoneinfo)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("module mount sha256 %s (moduleMountSHA holds %q)", want.sha, moduleMountSHA)
	wasm := buildTestWasm(t, pkg, "-trimpath")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir(), "ZONEINFO": zone}
	rc, _, rep := runExec(t, pkg, wasm, env, "-test.run=^TestModuleFails$", "-test.v")
	if rc != 1 {
		t.Fatalf("exit %d, want 1 (the fixture's deliberate failure)", rc)
	}
	h := traceHeaderOf(t, rep)
	if h.Exec["mount"] != execMountModule.headerVal() || h.Exec["mount_sha256"] != want.sha || h.Exec["guest_dir"] != execModuleGuestPath(modFixturePkg) {
		t.Errorf("header mount/mount_sha256/guest_dir = %q/%q/%q, want module/%s/%s (the fixture-local module mount)",
			h.Exec["mount"], h.Exec["mount_sha256"], h.Exec["guest_dir"], want.sha, execModuleGuestPath(modFixturePkg))
	}
	if h.Exec["mount_sha256"] != moduleMountSHA {
		t.Errorf("mount sha256 %q, want the pinned %q: the hash function, the module walk order or the module skip set moved", h.Exec["mount_sha256"], moduleMountSHA)
	}
}

// TestExecModuleLessPackageScope: a run whose package has no go.mod above it
// (moduleAt's no) takes the package scope at the package guest root, whatever
// the binary — exactly the runs before the module mount — and its own trace
// replays identically. (go test builds module-less packages in GOPATH mode,
// so the copy is built with GO111MODULE=off.)
func TestExecModuleLessPackageScope(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	root := t.TempDir()
	pkg := filepath.Join(root, "pkgless")
	if err := os.MkdirAll(filepath.Join(pkg, "testdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "testdata", "in.txt"), []byte("inside the package\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "p_test.go"), []byte("package pkgless\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestReadsInPackage(t *testing.T) {\n\tb, err := os.ReadFile(\"testdata/in.txt\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tt.Logf(\"in %q\", string(b))\n}\n\nfunc TestFails(t *testing.T) { t.Errorf(\"fails, so the run writes a trace\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "pkgless.test.wasm")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", out, ".")
	cmd.Dir = pkg
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=", "GO111MODULE=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c in %s: %v\n%s", pkg, err, b)
	}
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
	t.Chdir(pkg)
	var so, se bytes.Buffer
	rc := execMain([]string{out, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestFails$"}, func(k string) string { return env[k] }, &so, &se)
	if rc != 1 {
		t.Fatalf("exit %d, want 1 (the fixture's deliberate failure)\n%s%s", rc, so.String(), se.String())
	}
	repb, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], pkg), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(repb, &rep); err != nil {
		t.Fatal(err)
	}
	// Package scope: a trimmed binary keeps its path-independent guest paths
	// (the package directory at execVirtualDir, the fallback guest root),
	// and the header records no mount key.
	if rep.GuestDir != execVirtualDir {
		t.Errorf("report guest dir = %q, want %q (the package guest root)", rep.GuestDir, execVirtualDir)
	}
	raw, err := os.ReadFile(rep.Tests[0].Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.Exec["mount"]; ok {
		t.Errorf("module-less header records mount %q; want no key: %v", h.Exec["mount"], h.Exec)
	}
	if h.Exec["guest_dir"] != execVirtualDir || h.Exec["pkg"] != "pkgless" {
		t.Errorf("header guest_dir/pkg = %q/%q, want %q/pkgless (no module root): %v", h.Exec["guest_dir"], h.Exec["pkg"], execVirtualDir, h.Exec)
	}
	t.Chdir(pkg)
	var so2, se2 bytes.Buffer
	if rc2 := replayExec(rep.Tests[0].Seeds[0].Trace, h, body, "", "", execHostWarn, nil, &so2, &se2, false); rc2 != 1 || !strings.Contains(so2.String(), "identical trace") {
		t.Fatalf("replay of the module-less trace = %d, want 1 with an identical trace\nstdout=%q\nstderr=%q", rc2, so2.String(), se2.String())
	}
}

// TestSnapshotDirLimitBeforeRead: the walk refuses a tree over execMountMax
// on the Stat's size, before reading the file: m.bytes stays under the limit
// (a multi-GiB module must not be read whole to be refused) and the error is
// execMountTooBig naming the module root, which execMountFor falls back on.
// The post-read check below the Stat still guards a file that grows past the
// limit between the Stat and the read.
func TestSnapshotDirLimitBeforeRead(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/bigmod\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	big, err := os.Create(filepath.Join(root, "big.dat"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(execMountMax + 1); err != nil {
		t.Fatal(err)
	}
	if err := big.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = snapshotDir(root, execModuleDir, true, filepath.Join(root, "pkg"), "", "")
	var bigErr *execMountTooBig
	if !errors.As(err, &bigErr) {
		t.Fatalf("snapshotDir of a tree over the limit: %v; want execMountTooBig", err)
	}
	if bigErr.root != root || bigErr.kind != "module root" {
		t.Errorf("the limit error names %q (%q), want the module root %q", bigErr.root, bigErr.kind, root)
	}
}
