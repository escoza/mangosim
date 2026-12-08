package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
)

// fakeSimGo puts a fake go first and alone on PATH for a sim: replay: it
// writes the settings it was given to $KD_SEEN, the replay status $KD_STATUS
// to MANGOSIM_REPLAY_STATUS, and $KD_MANIFEST (when set) as DIR's
// MANIFEST.json, as a test binary's sim.Run would, and exits $KD_EXIT. It
// uses shell builtins only (there is no mkdir among them, so a test makes DIR
// empty first, which the DIR rules allow), and the test refuses to go on unless exec finds
// this fake, so it can never run the real go.
func fakeSimGo(t *testing.T) (seen string) {
	t.Helper()
	bin := t.TempDir()
	const script = `#!/bin/sh
printf 'keep=%s\nmax=%s\n' "$MANGOSIM_KEEP_DISK" "$MANGOSIM_KEEP_DISK_MAX_MB" > "$KD_SEEN"
printf '%s\n' "$KD_STATUS" > "$MANGOSIM_REPLAY_STATUS"
if [ -n "$KD_MANIFEST" ]; then printf '%s' "$KD_MANIFEST" > "$MANGOSIM_KEEP_DISK/MANIFEST.json"; fi
exit "$KD_EXIT"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if p, err := exec.LookPath("go"); err != nil || p != filepath.Join(bin, "go") {
		t.Fatalf("exec finds go at %q (%v), not the fake in %s: refusing to run", p, err, bin)
	}
	seen = filepath.Join(t.TempDir(), "seen")
	t.Setenv("KD_SEEN", seen)
	return seen
}

// emptyKeepDir makes dir, empty, and returns it.
func emptyKeepDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// simKeepTrace is a sim: trace of seed 3 whose replay line runs go test (the
// fake), in its own directory.
func simKeepTrace(t *testing.T) (string, host.Header) {
	t.Helper()
	h := host.Header{Target: "sim:kd", Seed: 3, Streams: host.StreamLayout, Replay: `MANGOSIM_REPLAY=t go test ./kd -run '^TestKD$' -count=1`}
	body := []byte("0s n0 a line\n")
	p := writeTraceFile(t, h, body)
	h, _, err := host.ReadTraceFile(h.Marshal(body), host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	return p, h
}

// simManifestOf is the MANIFEST.json the real writer makes for a run of run
// with trace hash sha and no capture.
func simManifestOf(t *testing.T, run diskkeep.RunInfo, sha string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "m")
	req, err := diskkeep.Parse(dir, "", keepEnvName)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := req.Open(run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Close(sha, true); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "MANIFEST.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestKeepDiskSimChildWithoutManifest: a sim: replay hands the setting to the
// go test child and then requires the MANIFEST.json of this trace (target,
// seed, trace hash) in DIR when the child reports identical or violating;
// without it the replay exits 2 (a child whose sim package predates the
// setting writes none). A child that reports differs or refused keeps its
// code. Each row is one input class and its expected exit.
func TestKeepDiskSimChildWithoutManifest(t *testing.T) {
	trace, h := simKeepTrace(t)
	run := diskkeep.RunInfo{Target: h.Target, Seed: h.Seed}
	good := simManifestOf(t, run, h.TraceSHA256)
	for _, c := range []struct {
		name, status, manifest, exit string
		rc                           int
		say                          string // on stderr, or for rc 0 and 1 the stdout line
	}{
		{"clean, manifest", "0 identical", good, "0", 0, "kept 0 captures (0 files, 0 bytes) in "},
		{"violating, manifest", "1 identical-violating", good, "1", 1, "kept 0 captures"},
		{"clean, no manifest", "0 identical", "", "0", 2, "the go test run wrote no disk tree"},
		{"violating, no manifest", "1 identical-violating", "", "1", 2, "the go test run wrote no disk tree"},
		{"other seed", "1 identical-violating", simManifestOf(t, diskkeep.RunInfo{Target: h.Target, Seed: 4}, h.TraceSHA256), "1", 2, "seed 4, not sim:kd seed 3"},
		{"other target", "1 identical-violating", simManifestOf(t, diskkeep.RunInfo{Target: "sim:other", Seed: 3}, h.TraceSHA256), "1", 2, "is of sim:other"},
		{"other trace", "1 identical-violating", simManifestOf(t, run, strings.Repeat("0", 64)), "1", 2, "has trace sha256 " + strings.Repeat("0", 64)},
		{"other format", "1 identical-violating", strings.Replace(good, `"format": 1`, `"format": 2`, 1), "1", 2, "format 2, want 1"},
		{"format 0", "1 identical-violating", strings.Replace(good, `"format": 1`, `"format": 0`, 1), "1", 2, "format 0, want 1"},
		{"no format key", "1 identical-violating", strings.Replace(good, "\"format\": 1,\n", "", 1), "1", 2, "format 0, want 1"},
		{"malformed", "1 identical-violating", good[:len(good)/2], "1", 2, "MANIFEST.json: unexpected end"},
		{"differs", "3 differs", "", "1", 3, "the replay differs from the recording"},
		{"refused", "2 refused", "", "1", 2, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			seen := fakeSimGo(t)
			t.Setenv("KD_STATUS", c.status)
			t.Setenv("KD_MANIFEST", c.manifest)
			t.Setenv("KD_EXIT", c.exit)
			dir := emptyKeepDir(t, filepath.Join(t.TempDir(), "keep"))
			rc, so, se := runReplay("-keep-disk", dir, trace)
			out := se
			if c.rc < 2 {
				out = so
			}
			if rc != c.rc || !strings.Contains(out, c.say) {
				t.Errorf("exit %d, want %d and %q\nstdout %s\nstderr %s", rc, c.rc, c.say, so, se)
			}
			if c.rc == 2 && strings.Contains(so, ": kept ") {
				t.Errorf("a refused tree printed the kept line: %q", so)
			}
			if strings.HasPrefix(c.status, "2 ") && strings.Contains(se, "MANIFEST.json") {
				t.Errorf("a refused child's replay was asked for its manifest: %q", se)
			}
			b, err := os.ReadFile(seen)
			if want := "keep=" + dir + "\nmax=1024\n"; err != nil || string(b) != want {
				t.Errorf("the child saw %q (%v), want %q", b, err, want)
			}
		})
	}
}

// walSimTrace records seed 1 of the wal example's planted bug (examples/wal,
// TestWALDemoBug: node 1 loses power four times) with the real go test, as a
// user's sim.Run test does, and returns its fail trace. Its replay line runs
// that go test again, with this tree's sim package.
func walSimTrace(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("runs go test on examples/wal")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	cmd := exec.Command("go", "test", "./examples/wal", "-run", "^TestWALDemoBug$", "-count=1")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "MANGOSIM_DEMO_BUG=1", "MANGOSIM_SEEDS=1:1", "MANGOSIM_J=1", "MANGOSIM_OUT="+out,
		"MANGOSIM_REPLAY=", keepEnvName+"=", keepEnvBoundVar+"=")
	b, err := cmd.CombinedOutput()
	traces, _ := filepath.Glob(filepath.Join(out, "wal-buggy", "fail", "*", "trace.txt"))
	if len(traces) != 1 {
		t.Fatalf("go test ./examples/wal (%v) wrote %d fail traces, want 1:\n%s", err, len(traces), b)
	}
	return traces[0]
}

// TestKeepDiskSimEnv: what reaches the go test child of a sim: replay. With
// the setting, DIR made absolute and the bound in MiB, through both front
// ends; without it, empty values even when this process inherited
// MANGOSIM_KEEP_DISK, so the child never captures behind the parent's back;
// and a non-empty DIR is refused before the child runs.
func TestKeepDiskSimEnv(t *testing.T) {
	trace, h := simKeepTrace(t)
	good := simManifestOf(t, diskkeep.RunInfo{Target: h.Target, Seed: h.Seed}, h.TraceSHA256)
	setChild := func(t *testing.T, manifest string) string {
		seen := fakeSimGo(t)
		t.Setenv("KD_STATUS", "1 identical-violating")
		t.Setenv("KD_MANIFEST", manifest)
		t.Setenv("KD_EXIT", "1")
		return seen
	}
	t.Run("off, inherited", func(t *testing.T) {
		seen := setChild(t, "")
		t.Setenv(keepEnvName, filepath.Join(t.TempDir(), "inherited"))
		t.Setenv(keepEnvBoundVar, "7")
		rc, so, se := runReplay(trace)
		b, _ := os.ReadFile(seen)
		if rc != 1 || string(b) != "keep=\nmax=\n" {
			t.Errorf("exit %d, child saw %q; want 1 and empty settings\n%s%s", rc, b, so, se)
		}
	})
	t.Run("relative dir and bound", func(t *testing.T) {
		seen := setChild(t, good)
		t.Chdir(t.TempDir())
		emptyKeepDir(t, "keep")
		rc, so, se := runReplay("-keep-disk", "keep", "-keep-disk-max-mb", "5", trace)
		b, _ := os.ReadFile(seen)
		abs, _ := filepath.Abs("keep")
		if rc != 1 || string(b) != "keep="+abs+"\nmax=5\n" || !strings.Contains(so, "kept 0 captures (0 files, 0 bytes) in "+abs) {
			t.Errorf("exit %d, child saw %q; want 1, %s and 5\n%s%s", rc, b, abs, so, se)
		}
	})
	t.Run("exec front", func(t *testing.T) {
		seen := setChild(t, good)
		dir := emptyKeepDir(t, filepath.Join(t.TempDir(), "keep"))
		var so, se bytes.Buffer
		env := map[string]string{"MANGOSIM_REPLAY": trace, keepEnvName: dir}
		rc := execMain([]string{"pkg.test"}, func(k string) string { return env[k] }, &so, &se)
		b, _ := os.ReadFile(seen)
		if rc != 1 || string(b) != "keep="+dir+"\nmax=1024\n" || !strings.Contains(so.String(), keepEnvName+": kept 0 captures") {
			t.Errorf("exit %d, child saw %q\n%s%s", rc, b, so.String(), se.String())
		}
	})
	t.Run("non-empty dir", func(t *testing.T) {
		seen := setChild(t, good)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "mine"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		rc, so, se := runReplay("-keep-disk", dir, trace)
		if _, err := os.Stat(seen); rc != 2 || err == nil || !strings.Contains(se, keepFlagName) {
			t.Errorf("exit %d (want 2), child ran: %v\n%s%s", rc, err == nil, so, se)
		}
	})
}
