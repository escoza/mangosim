package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// fakeShrinkGo puts a fake go first and alone on PATH for `mangosim shrink
// -sim`. It logs each call (working directory, arguments, the MANGOSIM_SHRINK
// and MANGOSIM_PLAN it saw) to the returned file, copies the request file the
// shrink child is given to $SH_REQ, writes $SH_STATUS to the status path
// that request names (a MANGOSIM_SHRINK run) or $SH_PLAN_STATUS to
// $MANGOSIM_PLAN_STATUS (a MANGOSIM_PLAN run), and exits $SH_EXIT (0 when
// unset). Shell builtins only; the test refuses to go on unless exec finds
// this fake, so it can never run the real go.
func fakeShrinkGo(t *testing.T) (log, req string) {
	t.Helper()
	bin := t.TempDir()
	const script = `#!/bin/sh
printf 'pwd=%s args=%s shrink=%s plan=%s\n' "$PWD" "$*" "$MANGOSIM_SHRINK" "$MANGOSIM_PLAN" >> "$SH_LOG"
if [ -n "$MANGOSIM_SHRINK" ]; then
  if [ -n "$SH_OUT" ]; then printf '%s\n' "$SH_OUT"; fi
  read -r line < "$MANGOSIM_SHRINK"
  printf '%s\n' "$line" > "$SH_REQ"
  st=${line##*\"status\":\"}; st=${st%%\"*}
  if [ -n "$SH_STATUS" ]; then printf '%s\n' "$SH_STATUS" > "$st"; fi
  exit "${SH_EXIT:-0}"
fi
if [ -n "$MANGOSIM_PLAN" ] && [ -n "$SH_PLAN_STATUS" ]; then printf '%s\n' "$SH_PLAN_STATUS" > "$MANGOSIM_PLAN_STATUS"; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if p, err := exec.LookPath("go"); err != nil || p != filepath.Join(bin, "go") {
		t.Fatalf("exec finds go at %q (%v), not the fake in %s: refusing to run", p, err, bin)
	}
	d := t.TempDir()
	log, req = filepath.Join(d, "log"), filepath.Join(d, "req")
	t.Setenv("SH_LOG", log)
	t.Setenv("SH_REQ", req)
	return log, req
}

func runShrinkCmd(args ...string) (int, string, string) {
	var so, se bytes.Buffer
	rc := shrinkCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

const (
	shrunkStatus = `{"outcome":"shrunk","seed":3,"start_faults":5,"kept_faults":2,"runs":9,"class":"log matching","classes":["log matching"],"trace_sha256":"abcdef0123456789abcdef"}`
	planSame     = `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef","classes":["agreement","log matching"]}`
)

// simShrinkTrace is a sim: trace whose replay line is `cd dir && ... -run
// pattern`, written to a new directory.
func simShrinkTrace(t *testing.T, target, replay string) string {
	t.Helper()
	h := host.Header{Target: target, Seed: 3, Streams: host.StreamLayout, Replay: replay}
	return writeTraceFile(t, h, []byte("0s n0 a line\n"))
}

// TestShrinkSimForwarding: every flag of mangosim shrink -sim reaches the go
// test child's request, the child runs the test the trace's header names in
// the directory it names, and the paths it is given are absolute (the child
// runs in the module's directory, not in this one).
func TestShrinkSimForwarding(t *testing.T) {
	// Clean, as the directory of a recorded trace is: a t.TempDir() under a
	// TMPDIR with a ".." (dispatch spells one <scratch>/gosim2/../tmp) keeps
	// the "..", and the child, started in that directory, logs a PWD of the
	// kernel's own spelling (the PWD it inherits names this test's directory,
	// so sh takes the cwd's), with no ".." in it.
	mod := filepath.Clean(t.TempDir())
	trace := simShrinkTrace(t, "sim:kd", "cd "+mod+" && MANGOSIM_REPLAY=t go test ./kd -run '^TestKD$/^a$' -count=1")
	wd := t.TempDir()
	t.Chdir(wd)
	for _, c := range []struct {
		name     string
		args     []string
		req      []string // substrings of the request file
		noReq    []string
		goArgs   string
		replayIn string // the printed replay line has this -o path
	}{
		{"defaults", nil,
			[]string{`"class":""`, `"budget":0`, `"merge":true`, `"out":"` + filepath.Join(filepath.Dir(trace), "shrunk.json") + `"`, `"trace":"` + trace + `"`},
			nil, "test ./kd -run ^TestKD$/^a$ -count=1 -timeout 0 -v", filepath.Join(filepath.Dir(trace), "shrunk.json")},
		{"class budget nomerge quiet", []string{"-class", "log matching", "-budget", "7", "-merge=false", "-q"},
			[]string{`"class":"log matching"`, `"budget":7`, `"merge":false`},
			[]string{`"merge":true`}, "test ./kd -run ^TestKD$/^a$ -count=1 -timeout 0", filepath.Join(filepath.Dir(trace), "shrunk.json")},
		{"relative -o", []string{"-o", "sub/s.json"},
			[]string{`"out":"` + filepath.Join(wd, "sub", "s.json") + `"`}, nil,
			"test ./kd -run ^TestKD$/^a$ -count=1 -timeout 0 -v", filepath.Join(wd, "sub", "s.json")},
	} {
		t.Run(c.name, func(t *testing.T) {
			log, req := fakeShrinkGo(t)
			t.Setenv("SH_STATUS", shrunkStatus)
			t.Setenv("SH_PLAN_STATUS", planSame)
			rc, so, se := runShrinkCmd(append([]string{"-sim", trace}, c.args...)...)
			if rc != 0 {
				t.Fatalf("rc %d\nstdout %s\nstderr %s", rc, so, se)
			}
			b, _ := os.ReadFile(req)
			for _, s := range c.req {
				if !strings.Contains(string(b), s) {
					t.Errorf("request %s lacks %s", b, s)
				}
			}
			for _, s := range c.noReq {
				if strings.Contains(string(b), s) {
					t.Errorf("request %s has %s", b, s)
				}
			}
			lg, _ := os.ReadFile(log)
			lines := strings.Split(strings.TrimSpace(string(lg)), "\n")
			if len(lines) != 2 { // the shrink, then the check in a new process
				t.Fatalf("go ran %d times, want 2 (the shrink and the final check):\n%s", len(lines), lg)
			}
			if !strings.HasPrefix(lines[0], "pwd="+mod+" args="+c.goArgs+" shrink=") {
				t.Errorf("shrink call %q, want pwd=%s args=%s", lines[0], mod, c.goArgs)
			}
			if !strings.HasPrefix(lines[1], "pwd="+mod+" args=test ./kd -run ^TestKD$/^a$ -count=1 shrink= ") || !strings.HasSuffix(lines[1], " plan="+c.replayIn) {
				t.Errorf("check call %q: want pwd=%s and a plain go test with plan=%s", lines[1], mod, c.replayIn)
			}
			want := "mangosim shrink: replay: cd " + mod + " && MANGOSIM_PLAN=" + c.replayIn + " go test ./kd -run '^TestKD$/^a$' -count=1\n"
			if !strings.Contains(so, want) {
				t.Errorf("stdout lacks the replay line %q:\n%s", want, so)
			}
			if !strings.Contains(so, "mangosim sim:kd: 5 -> 2 faults in 9 runs, keeps \"log matching\" (trace abcdef012345)") &&
				!strings.Contains(so, "mangosim shrink: sim:kd: 5 -> 2 faults in 9 runs, keeps \"log matching\" (trace abcdef012345)") {
				t.Errorf("stdout lacks the summary:\n%s", so)
			}
		})
	}
}

// TestShrinkSimQuotesTheReplayLine: a path with a space and a -run pattern
// with a slash and a dollar come out of the printed replay line quoted so sh
// reads them back as the same words (parseSimReplay is the reader).
func TestShrinkSimQuotesTheReplayLine(t *testing.T) {
	mod := t.TempDir()
	trace := simShrinkTrace(t, "sim:kd", "cd "+mod+" && MANGOSIM_REPLAY=t go test ./kd -run '^TestKD$/^a b$' -count=1")
	fakeShrinkGo(t)
	t.Setenv("SH_STATUS", shrunkStatus)
	t.Setenv("SH_PLAN_STATUS", planSame)
	out := filepath.Join(t.TempDir(), "o dir", "s.json")
	rc, so, se := runShrinkCmd("-sim", trace, "-o", out, "-q")
	if rc != 0 {
		t.Fatalf("rc %d\n%s\n%s", rc, so, se)
	}
	m := regexp.MustCompile(`(?m)^mangosim shrink: replay: (.*)$`).FindStringSubmatch(so)
	if m == nil {
		t.Fatalf("no replay line:\n%s", so)
	}
	want := "cd " + mod + " && MANGOSIM_PLAN='" + out + "' go test ./kd -run '^TestKD$/^a b$' -count=1"
	if m[1] != want {
		t.Errorf("replay line %q, want %q", m[1], want)
	}
	// What sh would read back from the line: the same -run pattern and plan.
	if got, err := exec.Command("/bin/sh", "-c", `shift 5; printf '%s\n' "$@"`, "x", "x", "x", "x", "x", "x").Output(); err != nil || len(got) == 0 {
		t.Skip("no sh")
	}
	got, err := exec.Command("/bin/sh", "-c", "f() { for a; do printf '[%s]' \"$a\"; done; }; g() { f \"$@\"; }; g "+strings.TrimPrefix(m[1], "cd "+mod+" && MANGOSIM_PLAN=")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if w := "[" + out + "][go][test][./kd][-run][^TestKD$/^a b$][-count=1]"; !strings.HasSuffix(string(got), w) {
		t.Errorf("sh reads the line back as %q, want it to end %q", got, w)
	}
}

// TestShrinkSimQuotesDirAndPackage: a module directory and a package path
// with a space come out of the replay line quoted, as the words the trace's
// own line had.
func TestShrinkSimQuotesDirAndPackage(t *testing.T) {
	mod := filepath.Join(t.TempDir(), "m d")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	trace := simShrinkTrace(t, "sim:kd", "cd '"+mod+"' && MANGOSIM_REPLAY=t go test './k d' -run '^TestKD$' -count=1")
	fakeShrinkGo(t)
	t.Setenv("SH_STATUS", shrunkStatus)
	t.Setenv("SH_PLAN_STATUS", planSame)
	out := filepath.Join(t.TempDir(), "s.json")
	rc, so, se := runShrinkCmd("-sim", trace, "-o", out, "-q")
	if rc != 0 {
		t.Fatalf("rc %d\n%s\n%s", rc, so, se)
	}
	want := "mangosim shrink: replay: cd '" + mod + "' && MANGOSIM_PLAN=" + out + " go test './k d' -run '^TestKD$' -count=1\n"
	if !strings.Contains(so, want) {
		t.Errorf("stdout lacks the replay line %q:\n%s", want, so)
	}
}

// TestShrinkSimRelativeTrace: a trace named by a relative path reaches the
// child as an absolute one, since the child runs in the module's directory.
func TestShrinkSimRelativeTrace(t *testing.T) {
	mod := t.TempDir()
	trace := simShrinkTrace(t, "sim:kd", "cd "+mod+" && MANGOSIM_REPLAY=t go test ./kd -run '^TestKD$' -count=1")
	t.Chdir(filepath.Dir(trace))
	_, req := fakeShrinkGo(t)
	t.Setenv("SH_STATUS", shrunkStatus)
	t.Setenv("SH_PLAN_STATUS", planSame)
	rc, so, se := runShrinkCmd("-sim", filepath.Base(trace), "-q")
	if rc != 0 {
		t.Fatalf("rc %d\n%s\n%s", rc, so, se)
	}
	b, _ := os.ReadFile(req)
	if w := `"trace":"` + trace + `"`; !strings.Contains(string(b), w) {
		t.Errorf("request %s lacks %s", b, w)
	}
}

// TestShrinkSimOutcomes: each input class of the two child runs and its exit.
// The shrink child: a status of outcome shrunk goes on to the check; refused
// prints the sim side's reason and exits 2; no status at all exits 2. The
// check child (a new process running the written plan): violating with the
// shrink's trace hash and class exits 0; a plan that is clean, inconclusive,
// refused, or gave no status exits 1; one that violates with another hash or
// another class exits 3 (the run is not deterministic).
func TestShrinkSimOutcomes(t *testing.T) {
	mod := t.TempDir()
	trace := simShrinkTrace(t, "sim:kd", "cd "+mod+" && MANGOSIM_REPLAY=t go test ./kd -run '^TestKD$' -count=1")
	for _, c := range []struct {
		name, shrink, plan string
		rc                 int
		so, se             string
		wantChildOut       bool // expect -q child output forwarded on stderr
	}{
		{"reproduces", shrunkStatus, planSame, 0, "5 -> 2 faults", "", false},
		{"no status", "", planSame, 2, "", "reported no shrink outcome", true},
		{"refused", `{"outcome":"refused","error":"mangosim: shrink REFUSED: the seed's run is clean"}`, planSame, 2, "", "mangosim shrink: the seed's run is clean", true},
		{"unknown key", `{"outcome":"shrunk","trace_sha256":"abcdef0123456789abcdef","bogus":1}`, planSame, 2, "", `unknown field "bogus"`, true},
		{"no outcome", `{"seed":3}`, planSame, 2, "", "reported no shrink outcome", true},
		{"shrunk without hash", `{"outcome":"shrunk","seed":3,"start_faults":5,"kept_faults":2,"runs":9,"class":"log matching","classes":["log matching"]}`, `{"outcome":"violating","classes":["log matching"]}`, 2, "", `has outcome "shrunk" with no trace_sha256`, true},
		{"check clean", shrunkStatus, `{"outcome":"clean","trace_sha256":"abcdef0123456789abcdef"}`, 1, "does not replay: its run is clean (the shrink's last run violated)", "", false},
		{"check inconclusive", shrunkStatus, `{"outcome":"inconclusive","trace_sha256":"abcdef0123456789abcdef"}`, 1, "does not replay: its run is inconclusive (the shrink's last run violated)", "", false},
		{"check refused", shrunkStatus, `{"outcome":"refused","error":"edited"}`, 1, "does not replay: its run is refused; edited (the shrink's last run violated)", "", false},
		{"check no status", shrunkStatus, "", 1, "reported no outcome", "", false},
		{"violating without hash", shrunkStatus, `{"outcome":"violating","classes":["log matching"]}`, 1, `has outcome "violating" with no trace_sha256`, "", false},
		{"class first of several", shrunkStatus, `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef","classes":["log matching","agreement"]}`, 0, "5 -> 2 faults", "", false},
		{"class middle of three", shrunkStatus, `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef","classes":["agreement","log matching","validity"]}`, 0, "5 -> 2 faults", "", false},
		{"class with detail", shrunkStatus, `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef","classes":["log matching (index 3)"]}`, 0, "5 -> 2 faults", "", false},
		{"class prefix without paren", shrunkStatus, `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef","classes":["log matchingx"]}`, 3, "the run is not deterministic", "", false},
		{"check other hash", shrunkStatus, `{"outcome":"violating","trace_sha256":"0000","classes":["log matching"]}`, 3, "the run is not deterministic", "", false},
		{"check other class", shrunkStatus, `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef","classes":["agreement"]}`, 3, "the run is not deterministic", "", false},
		{"check no class", shrunkStatus, `{"outcome":"violating","trace_sha256":"abcdef0123456789abcdef"}`, 3, "the run is not deterministic", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeShrinkGo(t)
			t.Setenv("SH_STATUS", c.shrink)
			t.Setenv("SH_PLAN_STATUS", c.plan)
			t.Setenv("SH_OUT", "child diagnostic output")
			rc, so, se := runShrinkCmd("-sim", trace, "-q")
			if rc != c.rc || !strings.Contains(so, c.so) || !strings.Contains(se, c.se) || (c.rc == 2 && so != "") {
				t.Errorf("rc %d, want %d, stdout containing %q, stderr containing %q\nstdout %s\nstderr %s", rc, c.rc, c.so, c.se, so, se)
			}
			if hasOut := strings.Contains(se, "child diagnostic output"); hasOut != c.wantChildOut {
				t.Errorf("stderr contains child output = %v, want %v\nstderr %s", hasOut, c.wantChildOut, se)
			}
		})
	}
}

// TestShrinkSimNotes: the caveats of sim's own summary reach the report line.
func TestShrinkSimNotes(t *testing.T) {
	for _, c := range []struct {
		st   string
		want string
	}{
		{`{"outcome":"shrunk","kept_faults":2,"scenario_faults":3,"class":"c"}`, "; 3 faults set by the scenario are not shrunk"},
		{`{"outcome":"shrunk","kept_faults":0,"class":"c"}`, "; the failure needs no planned fault, only the seed's schedule and its per-message faults"},
		{`{"outcome":"shrunk","kept_faults":1,"exhausted":true,"class":"c"}`, "; the budget ran out, so the plan may not be minimal"},
		{`{"outcome":"shrunk","kept_faults":1,"derived":["merged"],"class":"c"}`, "; the plan is derived (merged or retimed faults), not a subset of the seed's"},
		{`{"outcome":"shrunk","kept_faults":1,"class":"c"}`, ""},
	} {
		var st simShrinkStatus
		if err := json.Unmarshal([]byte(c.st), &st); err != nil {
			t.Fatal(err)
		}
		got := simShrinkNotes(&st)
		if (c.want == "" && got != "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: notes %q, want prefix %q", c.st, got, c.want)
		}
	}
}

// TestShrinkSimRefusals: the traces mangosim shrink -sim does not shrink, each
// refused with exit 2 before any go test runs, naming what to run instead.
func TestShrinkSimRefusals(t *testing.T) {
	for _, c := range []struct {
		name, target, replay, say string
	}{
		{"exec trace", "exec:./store", "", "shrink it with mangosim shrink -exec "},
		{"raft trace", "raft", "", "mangosim shrink without -sim shrinks raft runs"},
		{"sweep trace", "sim:sweep", "", "no replay command (it is a trace of a sim.Sweep"},
		{"odd replay line", "sim:kd", "go vet ./kd", "is not a go test command mangosim can run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			log, _ := fakeShrinkGo(t)
			trace := simShrinkTrace(t, c.target, c.replay)
			rc, so, se := runShrinkCmd("-sim", trace)
			if rc != 2 || !strings.Contains(se, c.say) || so != "" {
				t.Errorf("rc %d, want 2 and stderr containing %q\nstdout %s\nstderr %s", rc, c.say, so, se)
			}
			if _, err := os.Stat(log); err == nil {
				t.Errorf("go ran for a refused trace")
			}
		})
	}
	t.Run("usage", func(t *testing.T) {
		rc, _, se := runShrinkCmd("-sim")
		if rc != 2 || !strings.Contains(se, "usage: "+shrinkSimUsage) {
			t.Errorf("rc %d, stderr %s", rc, se)
		}
	})
	t.Run("missing trace", func(t *testing.T) {
		rc, _, se := runShrinkCmd("-sim", filepath.Join(t.TempDir(), "none.txt"))
		if rc != 2 || !strings.Contains(se, "no such file") {
			t.Errorf("rc %d, stderr %s", rc, se)
		}
	})
	t.Run("extra argument", func(t *testing.T) {
		log, _ := fakeShrinkGo(t)
		trace := simShrinkTrace(t, "sim:kd", "MANGOSIM_REPLAY=t go test ./kd -run '^T$' -count=1")
		rc, so, se := runShrinkCmd("-sim", trace, "other.txt")
		if rc != 2 || !strings.Contains(se, `unexpected argument "other.txt"`) || so != "" {
			t.Errorf("rc %d, stdout %s, stderr %s", rc, so, se)
		}
		if _, err := os.Stat(log); err == nil {
			t.Errorf("go ran with an extra argument")
		}
	})
	t.Run("negative budget", func(t *testing.T) {
		trace := simShrinkTrace(t, "sim:kd", "MANGOSIM_REPLAY=t go test ./kd -run '^T$' -count=1")
		rc, _, se := runShrinkCmd("-sim", trace, "-budget", "-1")
		if rc != 2 || !strings.Contains(se, "-budget -1 is negative") {
			t.Errorf("rc %d, stderr %s", rc, se)
		}
	})
}

// TestShrinkModesEveryTraceKind: every row of the mode table is reached by
// both spellings of its flag, takes the traces of its own target prefix past
// the target check, and refuses the traces of every other kind (naming the
// target) before it runs anything; the usage of no-argument shrink lists
// each row's usage line. A row added to the table is covered here with no
// edit: the kinds are the table's own prefixes plus raft.
func TestShrinkModesEveryTraceKind(t *testing.T) {
	kinds := []string{"raft"}
	for _, m := range shrinkModes {
		kinds = append(kinds, m.target+"kd")
	}
	for _, m := range shrinkModes {
		for _, spelling := range []string{"-", "--"} {
			for _, kind := range kinds {
				fakeShrinkGo(t)
				t.Setenv("SH_STATUS", shrunkStatus)
				t.Setenv("SH_PLAN_STATUS", planSame)
				trace := simShrinkTrace(t, kind, "MANGOSIM_REPLAY=t go test ./kd -run '^T$' -count=1")
				if !strings.HasPrefix(kind, "sim:") {
					trace = simShrinkTrace(t, kind, "")
				}
				rc, _, se := runShrinkCmd(spelling+m.flag, trace)
				refused := strings.Contains(se, `(target "`+kind+`")`)
				if want := !strings.HasPrefix(kind, m.target); refused != want {
					t.Errorf("%s%s on a %s trace: refused by target = %v, want %v (rc %d)\n%s", spelling, m.flag, kind, refused, want, rc, se)
				}
			}
		}
	}
	rc, _, se := runShrinkCmd("-no-such-flag")
	if rc != 2 {
		t.Fatalf("rc %d\n%s", rc, se)
	}
	for _, m := range shrinkModes {
		if !strings.Contains(se, m.usage) {
			t.Errorf("the usage lacks the %s row %q:\n%s", m.flag, m.usage, se)
		}
	}
}
