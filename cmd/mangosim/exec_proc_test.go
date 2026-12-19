package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/stdoverlay"
)

// X5: os/exec as child guests under mangosim exec. The fixture
// testdata/exec/execproc has a helper-process test, a shell script and a
// missing program.

const execprocDir = "testdata/exec/execproc"

func classes(rep *execReport) map[string]string {
	m := map[string]string{}
	for _, tt := range rep.Tests {
		m[tt.Name] = tt.Rollup
	}
	return m
}

// TestExecProcClassify: with the exec set the helper-process test passes,
// the shell script is unsupported(exec: <the script>), the missing program
// passes on the stock error, and the report names the sets. A replay of the
// unsupported run (argv[0] and the marker file come from the wasm's
// imports) gives the identical trace.
func TestExecProcClassify(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, execprocDir), defaultStd)
	rc, out, rep := runExec(t, execprocDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:4", "MANGOSIM_J": "2"})
	want := map[string]string{
		"TestHelperProcess": rollStablePass,
		"TestExecSelf":      rollStablePass,
		"TestExecSh":        rollUnsupported,
		"TestExecMissing":   rollStablePass,
	}
	got := classes(rep)
	for name, c := range want {
		if got[name] != c {
			t.Errorf("%s: %q, want %q\n%s", name, got[name], c, out)
		}
	}
	if rc != 3 {
		t.Errorf("exit %d, want 3 (one unsupported)\n%s", rc, out)
	}
	sh := testByName(rep, "TestExecSh")
	if sh == nil || !strings.Contains(sh.Reason, "exec: ./testdata/hello.sh") {
		t.Fatalf("TestExecSh: %+v, want a reason naming exec: ./testdata/hello.sh\n%s", sh, out)
	}
	if !strings.Contains(rep.StdSets, "exec") || rep.Hint != "" {
		t.Errorf("std sets %q, hint %q; want the exec set and no hint", rep.StdSets, rep.Hint)
	}
	if !strings.Contains(out, "unsupported") {
		t.Errorf("no unsupported line in the summary:\n%s", out)
	}
	rec := sh.Seeds[0]
	if rec.Trace == "" {
		t.Fatalf("no trace for the unsupported run: %+v", rec)
	}
	var so, se bytes.Buffer
	if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Fatalf("replay is not the identical trace:\n%s%s", so.String(), se.String())
	}
}

// TestExecProcSeedsAgree: the helper-process test's trace hash at a seed is
// the same in two runs (children are scheduled by the seed).
func TestExecProcSeedsAgree(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, execprocDir), defaultStd)
	hashes := func() []string {
		_, _, rep := runExec(t, execprocDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:5", "MANGOSIM_J": "2", "MANGOSIM_WHOLE": "1"})
		var h []string
		for _, tt := range rep.Tests {
			for _, s := range tt.Seeds {
				h = append(h, s.TraceSHA256)
			}
		}
		return h
	}
	a, b := hashes(), hashes()
	if len(a) != 5 || strings.Join(a, ",") != strings.Join(b, ",") {
		t.Errorf("trace hashes differ between two runs:\n%v\n%v", a, b)
	}
}

// TestExecProcNoOverlay: a binary built without the exec set keeps today's
// behaviour: the helper-process test fails (nothing can be started), and
// the report says which overlay is missing and how to get it.
func TestExecProcNoOverlay(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, execprocDir))
	outDir := t.TempDir()
	rc, out, rep := runExec(t, execprocDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2", "MANGOSIM_OUT": outDir})
	got := classes(rep)
	if got["TestExecSelf"] != rollStableFail || got["TestExecSh"] != rollStableFail {
		t.Errorf("classes %v, want TestExecSelf and TestExecSh stable-fail without the overlay\n%s", got, out)
	}
	if got["TestExecMissing"] != rollStablePass {
		t.Errorf("TestExecMissing %q, want stable-pass (the stock error is what it asserts)", got["TestExecMissing"])
	}
	if rc != 1 {
		t.Errorf("exit %d, want 1", rc)
	}
	if rep.StdSets != "none" || !strings.Contains(rep.Hint, `eval "$(mangosim env)"`) {
		t.Errorf("std sets %q, hint %q; want none and the mangosim env hint", rep.StdSets, rep.Hint)
	}
	if !strings.Contains(out, "hint: "+rep.Hint) {
		t.Errorf("the hint is not in the summary:\n%s", out)
	}
	md, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, execprocDir), "report.md"))
	if err != nil || !strings.Contains(string(md), "std overlay: none") {
		t.Errorf("report.md has no std overlay line:\n%s", md)
	}
}

const osexecDir = "testdata/exec/osexec"

// TestExecOsExecutable: os.Executable, what resource detectors
// (OpenTelemetry's process detector, traefik) read for the process name.
// Built with the exec set it answers host.SelfExe at every seed — the run's
// own output names the value (-test.v prints a passing test's output) — and
// built without the set it keeps today's behaviour, failing on the stock
// wasip1 error, so a path leaked to a binary that has no exec set is caught.
func TestExecOsExecutable(t *testing.T) {
	dir := filepath.Join(testWd, osexecDir)
	wasm := buildStdWasm(t, dir, "exec")
	rc, out, rep := runExec(t, osexecDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"}, "-test.v")
	if tt := testByName(rep, "TestExecutable"); rc != 0 || tt == nil || tt.Rollup != rollStablePass {
		t.Fatalf("exec set: exit %d, %+v, want TestExecutable stable-pass\n%s", rc, tt, out)
	}
	if !strings.Contains(out, "os.Executable = "+host.SelfExe) {
		t.Errorf("exec set: the run's output does not name os.Executable = %s:\n%s", host.SelfExe, out)
	}
	plain := buildTestWasm(t, dir)
	rc, out, rep = runExec(t, osexecDir, plain, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"})
	tt := testByName(rep, "TestExecutable")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
		t.Fatalf("no exec set: exit %d, %+v, want TestExecutable stable-fail\n%s", rc, tt, out)
	}
	if !strings.Contains(out, "os.Executable: Executable not implemented for wasip1") {
		t.Errorf("no exec set: the failure is not the stock wasip1 error:\n%s", out)
	}
}

const osexeconlyDir = "testdata/exec/osexeconly"

// TestExecOsExeconly: the detector's own shape — a binary whose only use of
// the question is os.Executable, with no os/exec anywhere, so it imports no
// function of the exec set and mangosim exec gives it the default argv[0]
// (host.DefaultArgv0) and no marker file. os.Executable answers
// host.SelfExe all the same, at every seed; the run's own output names the
// value.
func TestExecOsExeconly(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, osexeconlyDir), "exec")
	rc, out, rep := runExec(t, osexeconlyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"}, "-test.v")
	if tt := testByName(rep, "TestExecutable"); rc != 0 || tt == nil || tt.Rollup != rollStablePass {
		t.Fatalf("detector-only: exit %d, %+v, want TestExecutable stable-pass\n%s", rc, tt, out)
	}
	if !strings.Contains(out, "os.Executable = "+host.SelfExe) {
		t.Errorf("detector-only: the run's output does not name os.Executable = %s:\n%s", host.SelfExe, out)
	}
}

// TestExecExecutableOverlayPins: the overlay's executable() spells exactly
// the two argv[0] values mangosim gives a guest, and answers exactly
// host.SelfExe's value: its source holds both literals as the host defines
// them, so a literal changed on either side fails here by name.
func TestExecExecutableOverlayPins(t *testing.T) {
	src, err := stdoverlay.Source(stdoverlay.Exec, "os/executable_wasm.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, lit := range []string{strconv.Quote(host.SelfExe), strconv.Quote(host.DefaultArgv0)} {
		if !strings.Contains(string(src), lit) {
			t.Errorf("the overlay's executable() does not name %s:\n%s", lit, src)
		}
	}
}

const execnetDir = "testdata/exec/execnet"

// TestExecNetAndExec: a test binary built with the net and exec sets
// together (-std net,exec, and the default fastpath,net,exec) runs a child
// guest that dials the parent's stock net listener on loopback; the test
// passes at every seed and the report names both sets and net: simnet.
func TestExecNetAndExec(t *testing.T) {
	for _, std := range []string{"net,exec", defaultStd} {
		wasm := buildStdWasm(t, filepath.Join(testWd, execnetDir), std)
		rc, out, rep := runExec(t, execnetDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:4", "MANGOSIM_J": "2"})
		if rc != 0 {
			t.Fatalf("-std %s: exit %d\n%s", std, rc, out)
		}
		if c := classes(rep)["TestChildDialsParent"]; c != rollStablePass {
			t.Errorf("-std %s: TestChildDialsParent %q, want %q\n%s", std, c, rollStablePass, out)
		}
		if !strings.Contains(rep.StdSets, "net") || !strings.Contains(rep.StdSets, "exec") || rep.Net != netNoteSimnet || rep.Hint != "" {
			t.Errorf("-std %s: std sets %q, net %q, hint %q; want net and exec, simnet, no hint", std, rep.StdSets, rep.Net, rep.Hint)
		}
	}
}

// TestGuestLinesIgnoreChildren: a child guest's exit and error lines and
// its output do not set the test binary's exit code, host error or verdict.
func TestGuestLinesIgnoreChildren(t *testing.T) {
	tr := "" +
		"0.000000000 n0.0         | === RUN   TestX\n" +
		"0.000000001 n0.0/p4      spawn by n0.0: /mangosim/self.wasm -test.run=^TestHelper$\n" +
		"0.000000002 n0.0/p4      | FAIL\n" +
		"0.000000003 n0.0/p4      error something\n" +
		"0.000000004 n0.0/p4      exit 3\n" +
		"0.000000005 n0.0         | --- PASS: TestX (0.00s)\n" +
		"0.000000006 n0.0         exit 0\n"
	out, exit, _, _, hostErr := guestLines([]byte(tr))
	if exit != 0 || hostErr != "" || strings.Join(out.asWritten(), "|") != "=== RUN   TestX|--- PASS: TestX (0.00s)" {
		t.Errorf("out %q exit %d hostErr %q", out, exit, hostErr)
	}
}

// TestExecSelfFiles: argv[0] and the marker file only for a binary that
// imports mangosim.proc_spawn; otherwise the run is configured as before X5.
func TestExecSelfFiles(t *testing.T) {
	base := []host.File{{Path: "/tmp", Dir: true}}
	a0, f := execSelf(map[string]bool{"mangosim.sha256_block": true}, base)
	if a0 != "" || len(f) != 1 {
		t.Errorf("without the set: argv0 %q, %d files", a0, len(f))
	}
	a0, f = execSelf(map[string]bool{"mangosim.proc_spawn": true}, base)
	if a0 != host.SelfExe || len(f) != 3 || f[2].Path != host.SelfExe || len(base) != 1 {
		t.Errorf("with the set: argv0 %q, files %+v", a0, f)
	}
}

// TestEnvCmdExec: mangosim env writes the overlay for the exec set and prints
// export lines; a second call reuses the directory; -std none prints only
// GOOS and GOARCH; an unknown set is a usage error.
func TestEnvCmdExec(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	noGoTelemetry(t, cache)
	t.Setenv("GOFLAGS", "-mod=mod")
	run := func(args ...string) (int, string, string) {
		var so, se bytes.Buffer
		rc := envCmd(append(args, "-compat", "none"), &so, &se) // mangosim itself has x/sys
		return rc, so.String(), se.String()
	}
	rc, out, se := run("-std", "exec")
	if rc != 0 {
		skipNoOverlayStderr(t, rc, se) // the unknown-version refusal skips; anything else fails
	}
	env := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if k, ok := strings.CutPrefix(l, "unset "); ok && unsetKey(k) {
			continue // an earlier eval's setting this one clears
		}
		kv, ok := strings.CutPrefix(l, "export ")
		if !ok {
			t.Fatalf("line %q is neither an export nor an unset of a key env clears", l)
		}
		k, v, _ := strings.Cut(kv, "=")
		env[k] = strings.Trim(v, "'")
	}
	if env["GOOS"] != "wasip1" || env["GOARCH"] != "wasm" {
		t.Errorf("env %v", env)
	}
	flags, ov, ok := strings.Cut(env["GOFLAGS"], " -overlay=")
	if !ok || flags != "-mod=mod" {
		t.Fatalf("GOFLAGS %q, want the caller's -mod=mod kept first and an -overlay", env["GOFLAGS"])
	}
	if !strings.HasPrefix(ov, filepath.Join(cache, "mangosim", "std-")) {
		t.Errorf("overlay %q is not under the cache dir %q", ov, cache)
	}
	ov, ok = strings.CutSuffix(ov, " -trimpath")
	if !ok {
		t.Fatalf("GOFLAGS %q lacks -trimpath", env["GOFLAGS"])
	}
	b, err := os.ReadFile(ov)
	if err != nil {
		t.Fatal(err)
	}
	var js struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &js); err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range js.Replace {
		names = append(names, filepath.ToSlash(k))
	}
	for _, f := range []string{"/syscall/syscall_wasip1.go", "/os/pipe_wasm.go", "/os/wait_unimp.go", "/os/exec/lp_wasm.go"} {
		found := false
		for _, n := range names {
			found = found || strings.HasSuffix(n, f)
		}
		if !found {
			t.Errorf("overlay does not replace %s: %v", f, names)
		}
	}
	// Reused: the stamp is there and a rewrite would change the mtime.
	st1, _ := os.Stat(ov)
	rc2, out2, _ := run("-std", "exec")
	st2, _ := os.Stat(ov)
	if rc2 != 0 || out2 != out || !st1.ModTime().Equal(st2.ModTime()) {
		t.Errorf("second call: exit %d, same output %v, same overlay file %v", rc2, out2 == out, st1.ModTime().Equal(st2.ModTime()))
	}
	// net and exec together: one overlay with both sets' files, in a cache
	// directory of its own (not -std exec's), the same for either order.
	rc3, out3, se3 := run("-std", "net,exec")
	if rc3 != 0 {
		t.Fatalf("-std net,exec: exit %d: %s", rc3, se3)
	}
	ov3 := overlayOf(t, out3)
	if filepath.Dir(ov3) == filepath.Dir(ov) {
		t.Errorf("-std net,exec shares -std exec's cache dir %s", filepath.Dir(ov))
	}
	b3, err := os.ReadFile(ov3)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"/net/net_fake.go\"", "/net/fd_fake.go\"", "/syscall/syscall_wasip1.go\"", "/os/exec/lp_wasm.go\""} {
		if !strings.Contains(filepath.ToSlash(string(b3)), f) {
			t.Errorf("-std net,exec overlay does not replace %s:\n%s", f, b3)
		}
	}
	if rc4, out4, _ := run("-std", "exec,net"); rc4 != 0 || overlayOf(t, out4) != ov3 {
		t.Errorf("-std exec,net: exit %d, overlay %q, want %q", rc4, overlayOf(t, out4), ov3)
	}
	if rc, out, _ := run("-std", "none"); rc != 0 || out != "export GOOS=wasip1\nexport GOARCH=wasm\nexport GOFLAGS='-mod=mod -trimpath'\nexport MANGOSIM_ENV_USER_GOFLAGS=-mod=mod\nexport MANGOSIM_ENV_GOFLAGS='-mod=mod -trimpath'\nunset "+envUserGoflagsFileVar+"\nunset "+envGomodVar+"\n" {
		t.Errorf("-std none: exit %d, %q", rc, out)
	}
	// No go command ran with telemetry on: its sidecar would write into HOME
	// after the test (the flake that noGoTelemetry prevents).
	if ents, _ := os.ReadDir(filepath.Join(cache, ".config", "go", "telemetry")); len(ents) != 1 || ents[0].Name() != "mode" {
		t.Errorf("go telemetry left files in HOME: %v", ents)
	}
	if rc, _, se := run("-std", "nope"); rc != 2 || !strings.Contains(se, `unknown set "nope"`) {
		t.Errorf("-std nope: exit %d, %q", rc, se)
	}
}

// noGoTelemetry turns the go command's telemetry off in the HOME home. Every
// go command that finds no telemetry mode file there starts a sidecar process
// ("** telemetry **") that outlives it and writes into
// home/.config/go/telemetry, so a TempDir used as HOME could be removed while
// the sidecar still writes ("directory not empty"). The mode file "off" makes
// the go command start nothing and write nothing there.
func noGoTelemetry(t *testing.T, home string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := filepath.Join(home, ".config", "go", "telemetry")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// overlayOf is the -overlay path in the GOFLAGS line of mangosim env's output.
func overlayOf(t *testing.T, out string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "export GOFLAGS="); ok {
			if _, ov, ok := strings.Cut(strings.Trim(v, "'"), "-overlay="); ok {
				return strings.Fields(ov)[0]
			}
		}
	}
	t.Fatalf("no -overlay in:\n%s", out)
	return ""
}
