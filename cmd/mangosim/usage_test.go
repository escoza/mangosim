package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const usageExperimental = "\nexperimental commands (may change or be removed in any 0.x release):\n"

// milestoneCode is an internal plan or review code (D1, Q5, X3, S1, E2): a
// help text must not show one to a user.
var milestoneCode = regexp.MustCompile(`\b[DQXSE][0-9]+\b`)

// The short usage (mangosim -h, mangosim help, an unknown command) is the
// usage line, the stable subcommands and the two closing lines; the
// experimental group and the no-command mode are not in it. `mangosim help
// -all` has both, each group exactly once, and is the short form's lines
// followed by the rest (found by an outsider who could not discover the
// subcommands from the flags of the default mode).
func TestUsageShortAndAll(t *testing.T) {
	var sb, ab bytes.Buffer
	usage(&sb, false)
	usage(&ab, true)
	short, full := sb.String(), ab.String()
	const (
		usageHead = "usage: mangosim <command> [args]    (mangosim <command> -h for a command's flags)\n\ncommands:\n"
		usageMore = "\nmore: mangosim help -all   (experimental commands and the no-command kv mode)\ndocs: https://github.com/escoza/mangosim/blob/main/docs/README.md\n"
		usageKV   = "\nWithout a command, mangosim runs the 3-node kv spike guest under the host (experimental):\n"
	)
	// The short form: its head, the stable rows, the two closing lines, nothing after them.
	head, tail, ok := strings.Cut(short, usageMore)
	if !ok || tail != "" || !strings.HasPrefix(head, usageHead) {
		t.Fatalf("short usage is not its head, the stable rows and the two closing lines:\n%s", short)
	}
	for _, gone := range []string{usageExperimental, usageKV, "flags of that mode:"} {
		if strings.Contains(short, gone) {
			t.Errorf("short usage holds %q:\n%s", gone, short)
		}
	}
	// The -all form: the short form's head, then the experimental group (once), the no-command mode, the flags title.
	if !strings.HasPrefix(full, head) || !strings.HasPrefix(full[len(head):], usageExperimental) || strings.Count(full, usageExperimental) != 1 || strings.Count(full, "\ncommands:\n") != 1 || !strings.Contains(full, usageKV) || !strings.HasSuffix(full, "flags of that mode:\n") {
		t.Fatalf("-all usage is not the short form's lines, then the experimental group once, the kv mode and the flags title:\n%s", full)
	}
	for _, name := range []string{"test", "exec", "env", "replay", "view", "build", "check", "shrink", "sweep", "nightly", "hashes", "knownbug", "init", "targets", "bench", "guide", "raftsim", "report", "serve", "version"} {
		found := false
		for _, c := range commands {
			if c.name != name {
				continue
			}
			found = true
			if c.summary == "" || strings.Contains(c.summary, "\n") {
				t.Errorf("%s: summary %q is not one line", name, c.summary)
			}
			row := "\n  " + name + " "
			group := full[:strings.Index(full, usageExperimental)]
			if !c.stable {
				group = full[strings.Index(full, usageExperimental):]
			}
			if !strings.Contains(group, row) {
				t.Errorf("-all usage does not list %s under its group (stable=%v):\n%s", name, c.stable, full)
			}
			// The short form lists the stable commands and only them.
			if strings.Contains(short, row) != c.stable {
				t.Errorf("short usage lists %s: %v, want %v (stable=%v):\n%s", name, strings.Contains(short, row), c.stable, c.stable, short)
			}
		}
		if !found {
			t.Errorf("subcommand %s is not in the command table", name)
		}
	}
	if len(commands) != 20 {
		t.Errorf("%d commands; a new one needs a test entry above", len(commands))
	}
}

// mangosim help: the short usage on stdout, exit 0. -all (in each spelling)
// prints the whole of it and then the flags of the no-command mode, and only
// those (no -all of its own); -h is the short usage too, on stdout; a flag it
// does not know is exit 2 with the error and the usage on stderr.
func TestHelpCmd(t *testing.T) {
	var sb bytes.Buffer
	usage(&sb, false)
	short := sb.String()
	var ab bytes.Buffer
	usage(&ab, true)
	// The -all form: the whole usage, then the first and the last of the kv flags as the flag package prints them.
	const (
		kvFirst = "  -args string\n    \textra guest args (space separated)\n"
		kvLast  = "  -yield value\n    \tEXPERIMENTAL: percent chance, 0-100, that a guest built with the stdoverlay yield set calls runtime.Gosched at each channel op, select, sync.Mutex/RWMutex lock or unlock and time.Now (0 = off; env MANGOSIM_YIELD)\n"
	)
	for _, tc := range []struct {
		name string
		args []string
		all  bool // the row asks for the whole usage
	}{
		{"no args", nil, false},
		{"-all", []string{"-all"}, true},
		{"--all", []string{"--all"}, true},
		{"-all=true", []string{"-all=true"}, true},
		{"-all=false", []string{"-all=false"}, false},
		{"a bool flag takes no value: false is an extra argument", []string{"-all", "false"}, true},
		{"extra argument", []string{"test"}, false},
		{"-h", []string{"-h"}, false},
		{"--help", []string{"--help"}, false},
		{"-all -h", []string{"-all", "-h"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var so, se bytes.Buffer
			rc := helpCmd(tc.args, &so, &se)
			if rc != 0 || se.Len() != 0 {
				t.Fatalf("mangosim help %v: rc %d, stderr %q; want 0 and none", tc.args, rc, se.String())
			}
			got := so.String()
			if !tc.all {
				if got != short {
					t.Fatalf("mangosim help %v: not the short usage:\n%s", tc.args, got)
				}
				return
			}
			if !strings.HasPrefix(got, ab.String()) || !strings.HasSuffix(got, kvLast) || strings.Count(got, "flags of that mode:\n"+kvFirst) != 1 || strings.Contains(got, "-all") {
				t.Fatalf("mangosim help %v: not the whole usage followed by the kv flags (first %q, last the -yield block), with no -all of its own:\n%s", tc.args, kvFirst, got)
			}
		})
	}
	// A flag it does not know: exit 2, nothing on stdout, and on stderr the
	// flag package's error and then the short usage (with -all before it or
	// not: the usage is never the -all one on an error).
	const notDefined = "flag provided but not defined: -bogus\n"
	for _, args := range [][]string{{"-bogus"}, {"-all", "-bogus"}} {
		var so, se bytes.Buffer
		if rc := helpCmd(args, &so, &se); rc != 2 || so.Len() != 0 || se.String() != notDefined+short {
			t.Errorf("mangosim help %s: rc %d, stdout %q, stderr %q; want 2, no stdout, and the flag error then the short usage on stderr", strings.Join(args, " "), rc, so.String(), se.String())
		}
	}
}

// The usage texts and mangosim exec -h hold no internal milestone code.
func TestHelpHasNoMilestoneCodes(t *testing.T) {
	var sb, ab, hb bytes.Buffer
	usage(&sb, false)
	usage(&ab, true)
	helpCmd([]string{"-all"}, &hb, &bytes.Buffer{})
	for _, h := range []struct{ name, text string }{
		{"usage, short", sb.String()},
		{"usage, -all", ab.String()},
		{"mangosim help -all", hb.String()},
		{"mangosim exec -h", execHelp()},
	} {
		if m := milestoneCode.FindString(h.text); m != "" {
			t.Errorf("%s holds the milestone code %q", h.name, m)
		}
	}
	if t.Failed() {
		return
	}
	// The check is not vacuous: a code planted in each text is found.
	for _, h := range []struct{ name, text string }{
		{"usage", "commands:\n  test     run tests (Q5)\n"},
		{"exec -h", "MANGOSIM_WATCHDOG=DUR      the D4 watchdog, off by default\n"},
		{"other forms", "a D1 header; step X3; S1 and S2 rows; E9; Q6\n"},
	} {
		if m := milestoneCode.FindString(h.text); m == "" {
			t.Errorf("%s: a planted milestone code is not found in %q", h.name, h.text)
		}
	}
}

// The night's alarms (nightly.go; each one literal in its call) are read on
// the dashboard: none holds a plan code, any one or two capital letters and
// digits, a wider class than milestoneCode's, which missed N1 and P0. A text
// built away from the call is not seen.
func TestAlarmsHaveNoPlanCodes(t *testing.T) {
	src, err := os.ReadFile("nightly.go")
	if err != nil {
		t.Fatal(err)
	}
	texts := regexp.MustCompile(`\balarm\("((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(string(src), -1)
	if len(texts) != 19 {
		t.Fatalf("%d alarm texts in nightly.go, want 19 (a new alarm: bump the count)", len(texts))
	}
	planCode := regexp.MustCompile(`\b[A-Z]{1,2}[0-9]{1,2}\b`)
	for _, m := range texts {
		if code := planCode.FindString(m[1]); code != "" {
			t.Errorf("alarm holds the plan code %q: %s", code, m[1])
		}
	}
}

// mangosim env's usage line names the compat flags.
func TestUsageEnvNamesCompat(t *testing.T) {
	var so, se bytes.Buffer
	envCmd([]string{"-h"}, &so, &se)
	if !strings.Contains(se.String(), "usage: mangosim env [-std fastpath,net,exec,syscall,cleanup] [-dir D] [-compat all|none] [-modfile F]") {
		t.Errorf("mangosim env -h:\n%s", se.String())
	}
}

// The summary shows what each seed count means and, per sweep, which faults
// were actually exercised, with a warning for a clean sweep that mostly was
// not.
func TestSummarizeShowsFaultCoverageAndWarning(t *testing.T) {
	out := t.TempDir()
	os.MkdirAll(filepath.Join(out, "svc"), 0o755)
	os.WriteFile(filepath.Join(out, "svc", "shard.json"), []byte(`{"runs":100,"seed_from":1,"seed_to":100,"bad_seeds":[],"wall_seconds":1,"fault_runs":100,"fault_seeds":{"partition":100,"partition-held":60,"outside:kill":100}}`), 0o644)
	var w bytes.Buffer
	summarize(&w, out, "mangosim-out", time.Now().Add(-time.Minute), 0)
	s := w.String()
	for _, want := range []string{
		"inconclusive: no violation, but a check could not decide",
		"seeds where each fault hit during the workload (of 100): partition 100 (held traffic 60, dropped traffic 0), message lost 0, kill 0",
		"WARNING: clean, but only 0/100 seeds lost any message or crashed any node during the workload",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	// A target without fault data (raft) prints no coverage.
	os.WriteFile(filepath.Join(out, "svc", "shard.json"), []byte(`{"runs":3,"seed_from":1,"seed_to":3,"bad_seeds":[],"wall_seconds":1}`), 0o644)
	w.Reset()
	summarize(&w, out, "mangosim-out", time.Now().Add(-time.Minute), 0)
	if strings.Contains(w.String(), "exercised") {
		t.Errorf("coverage for a target that reports none:\n%s", w.String())
	}
}
