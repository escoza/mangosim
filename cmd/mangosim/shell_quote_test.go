package main

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// hostileArgs are guest arguments a terminal acts on, or that a shell reads
// specially once ANSI-C quoted, each with the bytes it must stay.
var hostileArgs = []struct{ name, arg string }{
	{"ESC CR (review 3130's probe)", "-test.outputdir=x\x1b[2J\x1b[31mRED\ry"},
	{"tab", "-test.outputdir=x\ty"},
	{"lone 8-bit CSI", "-test.outputdir=x\x9b2Jy"},
	{"LF", "a\nb"},
	{"bidi override", "a\u202eb"},
	{"ZWJ", "\U0001F469\u200d\U0001F680"},
	{"C1 NEL and DEL", "a\u0085b\x7fc"},
	{"invalid UTF-8", "\xff\xfe"},
	{"hex digit after an escape", "\x1bab\x1b0F\x01a\x0fF"},
	{"quote, backslash, bang, dollar, backtick", "\x1b'\\!$HOME`id`\"?"},
	{"graphic non-ASCII and U+FFFD", "\x1bé\ufffd"},
	{"plain", "-test.v"},
	{"space and quote, graphic", "a b'c"},
}

// bashArgv runs bash with words as the rest of a printf command line and
// returns the argv bash built, one entry per NUL. LC_ALL is the locale the
// words are read in: \xHH is a byte in any locale.
func bashArgv(t *testing.T, bash, locale, words string) []string {
	t.Helper()
	cmd := exec.Command(bash, "--norc", "--noprofile", "-c", `printf '%s\0' `+words)
	cmd.Env = append(os.Environ(), "LC_ALL="+locale)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash on %q: %v", words, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// TestShellQuoteRoundTrip: shellQuote of every hostile argument is a word a
// terminal acts on nothing in (termClean), and bash, in the C and a UTF-8
// locale, reads it back to exactly the argument's bytes; shellJoin of all of
// them reads back to the same argv.
func TestShellQuoteRoundTrip(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	var all []string
	for _, a := range hostileArgs {
		all = append(all, a.arg)
		q := shellQuote(a.arg)
		if bad := termClean(q); bad != "" {
			t.Errorf("%s: shellQuote %q holds %s", a.name, q, bad)
		}
		if termSafe(a.arg) != a.arg && !strings.HasPrefix(q, "$'") {
			t.Errorf("%s: shellQuote %q is not ANSI-C quoted", a.name, q)
		}
		for _, loc := range []string{"C", "C.UTF-8"} {
			if got := bashArgv(t, bash, loc, q); !slices.Equal(got, []string{a.arg}) {
				t.Errorf("%s: bash (LC_ALL=%s) reads %s as %q, want %q", a.name, loc, q, got, a.arg)
			}
		}
	}
	if got := bashArgv(t, bash, "C", shellJoin(all)); !slices.Equal(got, all) {
		t.Errorf("bash reads shellJoin as %q, want %q", got, all)
	}
}

// TestShellQuotePath: a path printed as a positional argument is read by bash
// as one word, and that word is the path (a relative one that starts with `-`
// as ./-...), which the flag parser then takes for the argument, never for a
// flag. The first rows sit on the guard's boundary: nothing, exactly `-`,
// one other byte, and a `-` that is not the first byte.
func TestShellQuotePath(t *testing.T) {
	for _, c := range []struct {
		in, word, want string
	}{
		{"", "", `''`},
		{"-", "./-", "./-"},
		{"x", "x", "x"},
		{"x-", "x-", "x-"},
		{"-x", "./-x", "./-x"},
		{"--", "./--", "./--"},
		{"./-x", "./-x", "./-x"},
		{"a/-x", "a/-x", "a/-x"},
		{"/abs/-x", "/abs/-x", "/abs/-x"},
		{".", ".", "."},
		{"..", "..", ".."},
		{"-a b", "./-a b", `'./-a b'`},
		{"-it's", "./-it's", `'./-it'\''s'`},
	} {
		got := shellQuotePath(c.in)
		words := []string{"mangosim", "view", c.word}
		if read := bashWords(t, "mangosim view "+got); got != c.want || !slices.Equal(read, words) {
			t.Errorf("shellQuotePath(%q) = %s, want %s: bash reads the line as %q, want %q", c.in, got, c.want, read, words)
			continue
		}
		var fs flag.FlagSet
		if err := fs.Parse(words[2:]); err != nil || fs.NArg() != 1 || fs.Arg(0) != c.word {
			t.Errorf("shellQuotePath(%q): the flag parser reads %q as %d arguments (%q), err %v", c.in, got, fs.NArg(), fs.Args(), err)
		}
	}
}

// TestShrinkExecReplayHintQuoted (review 3130's probe r1375r3-p397head): a
// faulted trace recorded through mangosim exec with a hostile guest argument
// shrinks (exit 0), no output byte is one a terminal acts on, and the
// printed replay command, read by bash, ends with the trace's own guest
// argv after "mangosim exec", as planReplayArgs gives it to a user: the
// header records the -test.v=test2json the runner ran the guest under, and
// the replay line prints -test.v=true so a pasted replay prints the plain
// layout (exec re-runs a guest with error marks under -test.v=test2json).
func TestShrinkExecReplayHintQuoted(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	wasm := buildTestWasm(t, tzDir)
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot := strings.TrimSpace(string(out))
	for _, a := range hostileArgs[:3] {
		t.Run(a.name, func(t *testing.T) {
			rc, so, rep := runExec(t, tzDir, wasm, map[string]string{"GOROOT": goroot, "MANGOSIM_SEEDS": "1:1", "MANGOSIM_FAULTS": "disk"}, "-test.run=^TestZoneThenFail$", a.arg)
			tt := testByName(rep, "TestZoneThenFail")
			if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
				t.Fatalf("recording: exit %d, no single TestZoneThenFail trace\n%s", rc, so)
			}
			raw, err := os.ReadFile(tt.Seeds[0].Trace)
			if err != nil {
				t.Fatal(err)
			}
			// The header is JSON, so an invalid byte is recorded as U+FFFD.
			h, _, err := host.ReadTraceFile(raw, host.TraceForView)
			if rec := strings.ToValidUTF8(a.arg, "�"); err != nil || h.Plan == nil || !slices.Contains(h.Args, rec) {
				t.Fatalf("trace header: err %v, plan %v, args %q lack %q", err, h.Plan != nil, h.Args, rec)
			}
			t.Setenv("GOROOT", goroot)
			t.Setenv("ZONEINFO", "")
			var sout, serr bytes.Buffer
			if rc := shrinkCmd([]string{"-exec", tt.Seeds[0].Trace, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-budget", "10", "-q"}, &sout, &serr); rc != 0 {
				t.Fatalf("shrink -exec: exit %d\nstdout %q\nstderr %q", rc, sout.String(), serr.String())
			}
			if bad := termClean(sout.String() + serr.String()); bad != "" {
				t.Errorf("%s in stdout %q stderr %q", bad, sout.String(), serr.String())
			}
			var hint string
			for _, l := range strings.Split(sout.String(), "\n") {
				if strings.HasPrefix(l, "mangosim shrink: replay: cd ") {
					hint = l
				}
			}
			_, words, ok := strings.Cut(hint, " mangosim exec ")
			if !ok {
				t.Fatalf("no replay line in stdout %q", sout.String())
			}
			want := append([]string{h.Exec["wasm"]}, planReplayArgs(h.Args)...)
			if got := bashArgv(t, bash, "C", words); !slices.Equal(got, want) {
				t.Errorf("bash reads the replay line's mangosim exec argv as %q, want %q\nline %q", got, want, hint)
			}
		})
	}
}
