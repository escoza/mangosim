package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"go.escoza.com/mangosim/host"
)

// termClean reports what in s a terminal would act on, or "" when nothing:
// an invalid byte, a C0 or C1 control rune or DEL (other than a line's final
// newline), a bidi control. It reads runes, so the continuation bytes of a
// valid rune (0x9f in U+1F469) are not mistaken for C1 bytes.
func termClean(s string) string {
	if !utf8.ValidString(s) {
		return "an invalid UTF-8 byte"
	}
	for i, r := range s {
		if r == '\n' && (i+1 == len(s) || s[i+1] != '\n') {
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || strings.ContainsRune("‪‫‬‭‮⁦⁧⁨⁩", r) {
			return fmt.Sprintf("raw %U at %d", r, i)
		}
	}
	return ""
}

// recordArgTrace records the report fixture's TestFail run again (its test
// binary, seed 1) with one more guest argument, through the real mangosim exec
// (execMain), and returns the trace path.
func recordArgTrace(t *testing.T, arg string) string {
	t.Helper()
	reportFixture(t)
	out := filepath.Join(t.TempDir(), "out")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out, "ZONEINFO": reportFix.zone}
	t.Chdir(filepath.Join(testWd, classifyDir))
	var so, se bytes.Buffer
	wasm := filepath.Join(reportFix.dir, "classify.test.wasm")
	if rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestFail$", arg}, func(k string) string { return env[k] }, &so, &se); rc != 1 {
		t.Fatalf("recording with %q: mangosim exec exited %d, want 1\n%s%s", arg, rc, so.String(), se.String())
	}
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, classifyDir), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("recording with %q: report %+v has no trace", arg, rep.Tests)
	}
	return rep.Tests[0].Seeds[0].Trace
}

// TestTraceFileGuestArgReplays: a trace mangosim exec records from a guest
// argument with a tab, a U+200D (an emoji ZWJ sequence) or ESC and CR (review
// 3127's probes) replays as on main: replay exits 1 with "identical trace",
// shrink -exec gets past the header and stops at the missing fault plan
// (exit 2), and report refuses (exit 2: the bundle it writes would hold the
// argument, which its own replay refuses). No output holds a byte a
// terminal acts on.
func TestTraceFileGuestArgReplays(t *testing.T) {
	for _, a := range []struct{ name, arg string }{
		{"tab", "-test.outputdir=x\ty"},
		{"ZWJ", "-test.outputdir=\U0001F469‍\U0001F680"},
		{"ESC CR", "-test.outputdir=x\x1b[2J\ry"},
	} {
		t.Run(a.name, func(t *testing.T) {
			p := recordArgTrace(t, a.arg)
			check := func(what string, rc, wantRC int, so, se, want string) {
				t.Helper()
				if rc != wantRC || !strings.Contains(so+se, want) {
					t.Errorf("%s: exit %d, want %d with %q\nstdout %q\nstderr %q", what, rc, wantRC, want, so, se)
				}
				if bad := termClean(so + se); bad != "" {
					t.Errorf("%s: %s in stdout %q stderr %q", what, bad, so, se)
				}
			}
			var so, se bytes.Buffer
			check("replay", replayCmd([]string{p}, &so, &se), 1, so.String(), se.String(), "identical trace")
			so.Reset()
			se.Reset()
			check("shrink -exec", shrinkCmd([]string{"-exec", p}, &so, &se), 2, so.String(), se.String(), "has no fault plan")
			e := newReportEnv(t, p, func(dir string, so, se io.Writer) (int, outcome) {
				return reproduceBundle(dir, so, se)
			})
			rc, rso, rse := e.run(t, "-o", filepath.Join(t.TempDir(), "bundle"), p)
			check("report", rc, 2, rso, rse, "want graphic characters only")
		})
	}
}

// TestParseTraceCheckedFields: the trace-file decode accepts any text in
// the guest's own args and env and refuses it in every field a reader
// prints (here the target, an exec parameter and the guest hash), with
// errHeaderText. The header carries this mangosim's stream layout, so the
// layout check (CheckStreams) passes and each row tests only the text.
func TestParseTraceCheckedFields(t *testing.T) {
	base := host.Header{Target: "exec:TestFail", Seed: 1, Args: []string{"-a"}, Env: []string{"K=v"}, Exec: map[string]string{"wasm": "/w"}, Streams: host.StreamLayout}
	rows := []struct {
		name string
		set  func(h *host.Header)
		bad  bool
	}{
		{"plain", func(h *host.Header) {}, false},
		{"arg tab", func(h *host.Header) { h.Args = []string{"-a=x\ty"} }, false},
		{"arg ESC", func(h *host.Header) { h.Args = []string{"-a=\x1b[2J"} }, false},
		{"env ZWJ", func(h *host.Header) { h.Env = []string{"K=a‍b"} }, false},
		{"env CR", func(h *host.Header) { h.Env = []string{"K=a\rb"} }, false},
		{"target ESC", func(h *host.Header) { h.Target += "\x1b[2J" }, true},
		{"exec value tab", func(h *host.Header) { h.Exec = map[string]string{"wasm": "/w\tx"} }, true},
		{"guest_sha256 CR", func(h *host.Header) { h.GuestSHA256 = "a\rb" }, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			h := base
			r.set(&h)
			_, _, err := parseTraceChecked(h.Marshal([]byte("body\n")), host.TraceForRerun)
			if r.bad != errors.Is(err, errHeaderText) || (!r.bad && err != nil) {
				t.Errorf("err %v, want refused %v", err, r.bad)
			}
		})
	}
}
