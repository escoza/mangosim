package sim

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// walKeep is the wal example's guest (examples/wal) under power losses: node
// 1 appends and fsyncs log records and loses power kills times, from 400 ms
// on, each restart 5 ms later. Its check always fails, so a sweep writes a
// trace of every seed, and a replay of it is identical-violating.
func walKeep(name string, kills int) Scenario {
	return Scenario{
		Name: name, Guest: "../examples/wal/guest", Nodes: 2, Stop: 3 * time.Second, Timeout: 30 * time.Second,
		Args: func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
		Tune: func(c *host.Config) {
			c.Disk.Torn = true
			step := 2400 * time.Millisecond / time.Duration(kills)
			for i := range kills {
				at := 400*time.Millisecond + time.Duration(i)*step
				c.Kills = append(c.Kills, host.Kill{Node: 1, At: at, RestartAt: at + 5*time.Millisecond, PowerLoss: true})
			}
		},
		Check: []Check{func(*Result) []string { return []string{"planted: every seed fails, so the sweep writes its trace"} }},
	}
}

// walTrace sweeps seed 1 of s and returns its fail trace and that trace's
// header.
func walTrace(t *testing.T, s Scenario) (string, host.Header) {
	t.Helper()
	out := t.TempDir()
	if _, err := Sweep(s, Options{A: 1, B: 1, Jobs: 1, Out: out}); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(out, s.Name, "fail"))
	if err != nil || len(ents) != 1 {
		t.Fatalf("want one fail trace of %s: %v %d", s.Name, err, len(ents))
	}
	trace := filepath.Join(out, s.Name, "fail", ents[0].Name(), "trace.txt")
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	return trace, h
}

// keepRun runs s under Run with env set (and MANGOSIM_KEEP_DISK* cleared
// unless env sets them) and returns what Run told t and the replay status
// file ("" when none was written).
func keepRun(t *testing.T, s Scenario, env map[string]string) (*recorder, string) {
	t.Helper()
	out := t.TempDir()
	status := filepath.Join(t.TempDir(), "status")
	for _, k := range []string{"MANGOSIM_REPLAY", "MANGOSIM_PLAN", "MANGOSIM_SHRINK", keepEnv, keepEnvBound} {
		t.Setenv(k, env[k])
	}
	t.Setenv("MANGOSIM_OUT", out)
	t.Setenv("MANGOSIM_SEEDS", "1:1")
	t.Setenv("MANGOSIM_J", "1")
	t.Setenv("MANGOSIM_REPLAY_STATUS", status)
	r := &recorder{name: "TestKeep/" + s.Name}
	Run(r, s)
	b, _ := os.ReadFile(status)
	if _, err := os.Stat(filepath.Join(out, s.Name)); err == nil && env["MANGOSIM_REPLAY"] == "" && env[keepEnv] != "" {
		t.Errorf("a refused %s run swept: %s exists", keepEnv, filepath.Join(out, s.Name))
	}
	return r, string(b)
}

// simManifest is the part of MANIFEST.json these tests read.
type simManifest struct {
	Target   string `json:"target"`
	Seed     uint64 `json:"seed"`
	TraceSHA string `json:"trace_sha256"`
	Captures []struct {
		Dir   string `json:"dir"`
		Point string `json:"point"`
		Node  int    `json:"node"`
		Files []struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"files"`
	} `json:"captures"`
}

// noTree fails when dir exists: a refused or skipped run must not make it.
func noTree(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("%s exists: this run must not create the directory", dir)
	}
}

// noManifest fails when dir holds a MANIFEST.json.
func noManifest(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "MANIFEST.json")); err == nil {
		t.Errorf("%s has MANIFEST.json: the tree must not claim to be whole", dir)
	}
}

// errsHave fails unless one of r's errors holds want.
func errsHave(t *testing.T, r *recorder, want string) {
	t.Helper()
	if !slices.ContainsFunc(r.errs, func(e string) bool { return strings.Contains(e, want) }) {
		t.Errorf("no error holds %q: %q", want, r.errs)
	}
}

// TestSimReplayKeepDisk: a sim.Run replay with MANGOSIM_KEEP_DISK writes the
// tree of the replayed seed, the power losses and the end, and MANIFEST.json
// naming this trace, and the replay itself is unchanged: the same status
// (identical-violating, so the run's trace is the recorded one byte for
// byte) and the same errors as the replay without the setting. A sim package
// without the capture ignores the setting and writes no MANIFEST.json.
func TestSimReplayKeepDisk(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and replays it")
	}
	s := walKeep("wal-keep", 4)
	trace, h := walTrace(t, s)
	r0, st0 := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": trace})
	if st0 != "1 identical-violating\n" {
		t.Fatalf("replay without the setting: status %q, errs %q", st0, r0.errs)
	}
	dir := filepath.Join(t.TempDir(), "keep")
	r1, st1 := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": trace, keepEnv: dir})
	if st1 != st0 || !slices.Equal(r1.errs, r0.errs) {
		t.Errorf("with %s: status %q errs %q\nwithout: status %q errs %q", keepEnv, st1, r1.errs, st0, r0.errs)
	}
	b, err := os.ReadFile(filepath.Join(dir, "MANIFEST.json"))
	if err != nil {
		t.Fatalf("no MANIFEST.json: %v", err)
	}
	var m simManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.Target != "sim:wal-keep" || m.Seed != 1 || m.TraceSHA != h.TraceSHA256 {
		t.Errorf("manifest of %s seed %d trace %s, want sim:wal-keep seed 1 trace %s", m.Target, m.Seed, m.TraceSHA, h.TraceSHA256)
	}
	var points []string
	walFiles := 0
	for _, c := range m.Captures {
		points = append(points, c.Dir+"="+c.Point)
		for _, f := range c.Files {
			if c.Point == "power-loss" && filepath.Base(f.Path) == "wal" {
				walFiles++
				if fi, err := os.Stat(filepath.Join(dir, c.Dir, filepath.FromSlash(f.Path))); err != nil || fi.Size() != f.Size {
					t.Errorf("%s/%s: %v, want %d bytes", c.Dir, f.Path, err, f.Size)
				}
			}
		}
	}
	want := []string{"crash-0001-n1=power-loss", "crash-0002-n1=power-loss", "crash-0003-n1=power-loss", "crash-0004-n1=power-loss", "end-n0=end", "end-n1=end"}
	if !slices.Equal(points, want) {
		t.Errorf("captures %q, want %q", points, want)
	}
	if walFiles == 0 {
		t.Errorf("no power-loss capture holds the guest's wal file: %s", b)
	}
}

// TestSimKeepDiskRefusals: MANGOSIM_KEEP_DISK goes with MANGOSIM_REPLAY only,
// and a replay whose tree is not whole, or that is not the recorded run, has
// no MANIFEST.json. Each row says what Run tells t, the status, and what is in
// DIR.
func TestSimKeepDiskRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and replays it")
	}
	s := walKeep("wal-keep", 4)
	trace, _ := walTrace(t, s)
	plan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(plan, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Run("sweep", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "keep")
		r, st := keepRun(t, s, map[string]string{keepEnv: dir})
		errsHave(t, r, keepEnv+" needs MANGOSIM_REPLAY")
		if st != "" || len(r.errs) != 1 {
			t.Errorf("status %q errs %q, want only the refusal", st, r.errs)
		}
		noTree(t, dir)
	})
	t.Run("bound without dir", func(t *testing.T) {
		r, _ := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": trace, keepEnvBound: "5"})
		errsHave(t, r, keepEnvBound+" without "+keepEnv)
	})
	for _, re := range []string{"MANGOSIM_PLAN", "MANGOSIM_SHRINK"} {
		t.Run(re, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "keep")
			r, st := keepRun(t, s, map[string]string{re: plan, keepEnv: dir})
			errsHave(t, r, keepEnv+" goes with MANGOSIM_REPLAY only: "+re)
			if st != "" || len(r.errs) != 1 {
				t.Errorf("status %q errs %q, want only the refusal", st, r.errs)
			}
			noTree(t, dir)
		})
	}
	t.Run("other scenario", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "keep")
		other := walKeep("wal-other", 4)
		r, st := keepRun(t, other, map[string]string{"MANGOSIM_REPLAY": trace, keepEnv: dir})
		if len(r.errs) != 0 || st != "" {
			t.Errorf("a trace of another scenario: status %q errs %q, want skipped", st, r.errs)
		}
		noTree(t, dir)
	})
	t.Run("non-empty dir", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "mine"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		r, st := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": trace, keepEnv: dir})
		errsHave(t, r, "replay REFUSED ("+keepEnv+")")
		if st != "2 refused\n" {
			t.Errorf("status %q, want refused", st)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 1 {
			t.Errorf("DIR holds %d entries, want only the planted one", len(ents))
		}
	})
	t.Run("differs", func(t *testing.T) {
		edited := editBody(t, trace)
		r0, st0 := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": edited})
		dir := filepath.Join(t.TempDir(), "keep")
		r1, st1 := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": edited, keepEnv: dir})
		if !strings.HasPrefix(st0, "3 ") || st1 != st0 {
			t.Errorf("an edited body: status %q with %s, %q without; want differs (3) for both\nerrs %q", st1, keepEnv, st0, r1.errs)
		}
		errsHave(t, r1, "did not reproduce the recorded trace")
		if len(r1.errs) != len(r0.errs)+1 {
			t.Errorf("errs %q, want those without the setting (%q) and the tree's", r1.errs, r0.errs)
		}
		noManifest(t, dir)
	})
	t.Run("differs same length", func(t *testing.T) {
		edited := editBodyByte(t, trace)
		r0, st0 := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": edited})
		dir := filepath.Join(t.TempDir(), "keep")
		r1, st1 := keepRun(t, s, map[string]string{"MANGOSIM_REPLAY": edited, keepEnv: dir})
		if !strings.HasPrefix(st0, "3 ") || st1 != st0 {
			t.Errorf("a same-length edited body: status %q with %s, %q without; want differs (3) for both\nerrs %q", st1, keepEnv, st0, r1.errs)
		}
		errsHave(t, r1, "did not reproduce the recorded trace")
		if len(r1.errs) != len(r0.errs)+1 {
			t.Errorf("errs %q, want those without the setting (%q) and the tree's", r1.errs, r0.errs)
		}
		noManifest(t, dir)
	})
	t.Run("run errors", func(t *testing.T) {
		// The run is stopped by the scenario's wall-time limit: the replay
		// is refused as without the setting, and the tree is ended without
		// a manifest.
		stopped := s
		stopped.Timeout = time.Nanosecond
		dir := filepath.Join(t.TempDir(), "keep")
		r, st := keepRun(t, stopped, map[string]string{"MANGOSIM_REPLAY": trace, keepEnv: dir})
		if st != "2 refused\n" {
			t.Errorf("status %q, want refused", st)
		}
		errsHave(t, r, "could not run")
		errsHave(t, r, "the tree in "+dir+" is incomplete")
		noManifest(t, dir)
	})
	t.Run("bound", func(t *testing.T) {
		// 200 power losses: each capture directory alone is charged 4 KiB,
		// so the tree passes 1 MiB inside the run; the replay itself still
		// reproduces, and is refused only for the tree.
		many := walKeep("wal-keep-many", 200)
		mtrace, _ := walTrace(t, many)
		_, st0 := keepRun(t, many, map[string]string{"MANGOSIM_REPLAY": mtrace})
		dir := filepath.Join(t.TempDir(), "keep")
		r, st := keepRun(t, many, map[string]string{"MANGOSIM_REPLAY": mtrace, keepEnv: dir, keepEnvBound: "1"})
		if st0 != "1 identical-violating\n" || st != "2 refused\n" {
			t.Errorf("status %q with a 1 MiB bound (want refused), %q without (want identical-violating)", st, st0)
		}
		errsHave(t, r, "the tree in "+dir+" is incomplete")
		noManifest(t, dir)
		if _, err := os.Stat(filepath.Join(dir, "crash-0001-n1")); err != nil {
			t.Errorf("the captures before the bound were not written: %v", err)
		}
	})
}

// editBody appends a line to trace's body and rewrites trace_sha256 to match,
// into a new file: it loads, and its replay differs.
func editBody(t *testing.T, trace string) string {
	t.Helper()
	return editTrace(t, trace, "edited.txt", func(body []byte) []byte {
		return append(append([]byte{}, body...), "edited line\n"...)
	})
}

// editBodyByte flips the first byte of trace's body without changing its
// length and rewrites trace_sha256 to match, into a new file: it loads, and
// its replay differs from a recording of the same length.
func editBodyByte(t *testing.T, trace string) string {
	t.Helper()
	return editTrace(t, trace, "edited-byte.txt", func(body []byte) []byte {
		body = append([]byte{}, body...)
		body[0] ^= 1
		return body
	})
}

// editTrace writes trace's body as editBody leaves it, with trace_sha256
// rewritten to match, into the new file name: it loads, and its replay differs.
func editTrace(t *testing.T, trace, name string, edit func([]byte) []byte) string {
	t.Helper()
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	body = edit(body)
	sum := sha256.Sum256(body)
	h.TraceSHA256 = hex.EncodeToString(sum[:])
	out := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(out, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}

// helperRec is a recorder that notes the function of each Helper call.
type helperRec struct {
	recorder
	frames []string // the function of each Helper caller, in call order
}

// Helper notes the function that called it (inlined frames included).
func (h *helperRec) Helper() {
	pcs := make([]uintptr, 1)
	runtime.Callers(2, pcs)
	f, _ := runtime.CallersFrames(pcs).Next()
	h.frames = append(h.frames, f.Function)
}

// TestReplayFramesAreHelpers: every function between Run and the replay's
// t.Errorf marks itself a helper, so go test reports a replay's failure at
// the user's Run call, not inside sim. The replay is of a trace file that
// does not exist, so it fails at once.
func TestReplayFramesAreHelpers(t *testing.T) {
	for _, k := range []string{"MANGOSIM_PLAN", "MANGOSIM_SHRINK", keepEnv, keepEnvBound} {
		t.Setenv(k, "")
	}
	t.Setenv("MANGOSIM_REPLAY", filepath.Join(t.TempDir(), "missing.txt"))
	t.Setenv("MANGOSIM_REPLAY_STATUS", "")
	h := &helperRec{recorder: recorder{name: "TestFrames/wal-frames"}}
	Run(h, walKeep("wal-frames", 1))
	if len(h.errs) == 0 {
		t.Fatalf("the replay of a missing trace reported no error; Helper frames %q", h.frames)
	}
	for _, f := range []string{"sim.replay", "sim.replayKept", "sim.replayStatus"} {
		if !slices.ContainsFunc(h.frames, func(fn string) bool { return strings.HasSuffix(fn, "/"+f) }) {
			t.Errorf("%s does not call t.Helper: Helper frames %q", f, h.frames)
		}
	}
}
