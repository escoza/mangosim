package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// hostileReasons are guest reasons a terminal acts on: each must reach the
// verdict line quoted.
var hostileReasons = []struct{ name, reason string }{
	{"ESC", "panic: \x1b[2J\x1b[31mred"},
	{"CR", "panic: a\rmangosim replay: exec:T seed 1: identical trace"},
	{"LF", "panic: a\nmangosim replay: exec:T seed 1: identical trace"},
	{"bidi override", "panic: a‮b"},
	{"lone 8-bit CSI", "\x9b2J"},
	{"invalid UTF-8", "panic: \xff\xfe"},
}

// TestReplayRunStubbedReason drives both replay forms' verdict printer
// through a stub run whose outcome holds a hostile reason and whose header
// target holds ESC (RR4): replayRun (the bundle form, on the recording
// machine and on another one, whose note ends the "trace differs" line) and
// replayExecWith (the trace-file form, replayExec past loadExecRun). Every
// result shape is run:
// no trace, trace differs, identical, identical with a "not a failure" note.
// The output holds no byte a terminal acts on, and exactly the verdict
// lines of that shape, each one line.
func TestReplayRunStubbedReason(t *testing.T) {
	body := []byte("trace body\n")
	sum := sha256.Sum256(body)
	same := hex.EncodeToString(sum[:])
	h := host.Header{Target: "exec:TestFail\x1b[2J\r", Seed: 7}
	shapes := []struct {
		name  string
		res   *host.Result
		class string
		rc    int
		lines int
		has   string
	}{
		{"no trace", nil, clsFail, 3, 1, "no trace to compare"},
		{"trace differs", &host.Result{TraceHash: strings.Repeat("0", 64)}, clsFail, 3, 1, "trace differs"},
		{"identical", &host.Result{TraceHash: same}, clsFail, 1, 1, "identical trace"},
		{"identical, note", &host.Result{TraceHash: same}, clsUnsupported, 3, 2, "not a failure"},
	}
	// The bundle form recorded on another machine: osNote is appended to the
	// "trace differs" line, a branch of its own.
	machine := osNote(viewer.ReportTool{OS: "plan9", Arch: "mips"}, "linux", "amd64")
	forms := []struct {
		name    string
		machine string
		run     func(run runOnce, so, se *bytes.Buffer) int
	}{
		{"replayRun", "", func(run runOnce, so, se *bytes.Buffer) int {
			rc, _ := replayRun(h, body, "", "", run, so)
			return rc
		}},
		{"replayRun, other machine", machine, func(run runOnce, so, se *bytes.Buffer) int {
			rc, _ := replayRun(h, body, machine, "", run, so)
			return rc
		}},
		{"replayExecWith", "", func(run runOnce, so, se *bytes.Buffer) int {
			return replayExecWith(h, body, func() (runOnce, string, error) { return run, "", nil }, so, se)
		}},
	}
	for _, f := range forms {
		for _, s := range shapes {
			for _, r := range hostileReasons {
				t.Run(f.name+"/"+s.name+"/"+r.name, func(t *testing.T) {
					run := func(context.Context, host.CrashMode, *host.Plan) (*host.Result, outcome) {
						return s.res, outcome{Class: s.class, Reason: r.reason}
					}
					var so, se bytes.Buffer
					rc := f.run(run, &so, &se)
					out := so.String()
					if rc != s.rc {
						t.Errorf("exit %d, want %d", rc, s.rc)
					}
					if bad := termClean(out + se.String()); bad != "" {
						t.Errorf("%s in stdout %q stderr %q", bad, out, se.String())
					}
					lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
					if !strings.HasSuffix(out, "\n") || len(lines) != s.lines || se.Len() != 0 {
						t.Errorf("want %d stdout lines and no stderr; stdout %q stderr %q", s.lines, out, se.String())
					}
					for _, l := range lines {
						if !strings.HasPrefix(l, `mangosim replay: "exec:TestFail\x1b[2J\r" seed 7: `) {
							t.Errorf("line %q is not a verdict line with the target quoted", l)
						}
					}
					if !strings.Contains(out, s.has) {
						t.Errorf("stdout %q lacks %q", out, s.has)
					}
					if note := "; " + f.machine + "\n"; f.machine != "" && s.res != nil && s.res.TraceHash != same && !strings.HasSuffix(out, note) {
						t.Errorf("trace differs line %q does not end with %q", out, note)
					}
				})
			}
		}
	}
}

// TestReplayExecOpenErrorQuoted: replayExecWith prints loadExecRun's refusal
// (a Header.Diff list, an open error naming a recorded path) through
// termSafeErr: one quoted line when any line of it holds a byte a terminal
// acts on, wherever that line is; as it is, line breaks kept, otherwise.
func TestReplayExecOpenErrorQuoted(t *testing.T) {
	rows := []struct {
		name, err, want string
	}{
		{"benign Diff list kept", "refusing to replay t (seed 1): build differs\n  host: trace has a, this build has b",
			"mangosim replay: refusing to replay t (seed 1): build differs\n  host: trace has a, this build has b\n"},
		{"hostile first line", "open /x\x1b[31mRED: no such file\n  (pass -wasm)", ""},
		{"hostile middle line", "refusing\n  guest_sha256: trace has \x1b[2J\rFORGED, this build has b\n  host: same", ""},
		{"hostile last line", "refusing\n  go: trace has ‮golang", ""},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			var so, se bytes.Buffer
			rc := replayExecWith(host.Header{Target: "exec:T"}, nil, func() (runOnce, string, error) { return nil, "", errors.New(r.err) }, &so, &se)
			if rc != 2 || so.Len() != 0 {
				t.Errorf("exit %d stdout %q, want 2 and no stdout", rc, so.String())
			}
			got := se.String()
			if r.want != "" {
				if got != r.want {
					t.Errorf("stderr %q, want %q", got, r.want)
				}
				return
			}
			if bad := termClean(got); bad != "" || strings.Count(got, "\n") != 1 {
				t.Errorf("want one quoted line, got %q (%s)", got, bad)
			}
		})
	}
}
