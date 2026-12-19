package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

const (
	// guestenvDir is the fixture whose one test prints its environment, one
	// guestenvPrefix line per variable.
	guestenvDir = "testdata/exec/guestenv"
	// guestenvPrefix starts each line that test prints.
	guestenvPrefix = "guestenv "
	// zoneinfoEnv is the one variable a -trimpath binary's guest gets on top
	// of the two every guest gets, as mangosim exec -h names it.
	zoneinfoEnv = "ZONEINFO=/mangosim/zoneinfo.zip"
	// guestEnvSentence starts the help's sentence on the guest's environment.
	guestEnvSentence = "The guest's environment is exactly"
	// pwdHostPaths is PWD as the help writes it for a binary that keeps the
	// host paths; a row's want holds it until the run names the directory.
	pwdHostPaths = "PWD=<the package directory>"
)

// capsWord is a variable name as the help's environment sentence writes it.
var capsWord = regexp.MustCompile(`[A-Z][A-Z_]+`)

// helpEnvNames returns the variables the guest-environment sentence of the
// exec help names: the all-caps words from guestEnvSentence up to the next
// period, sorted, each once. nil when the help has no such sentence.
func helpEnvNames(help string) []string {
	_, s, ok := strings.Cut(help, guestEnvSentence)
	if !ok {
		return nil
	}
	s, _, _ = strings.Cut(s, ".")
	names := capsWord.FindAllString(s, -1)
	slices.Sort(names)
	return slices.Compact(names)
}

// guestEnvOf returns the variables the fixture printed in out (mangosim
// exec's stdout with -test.v), in print order: the text after guestenvPrefix
// of each line that starts with the whole prefix, a trailing \r dropped.
// Anything else in out is left out.
func guestEnvOf(out string) []string {
	var env []string
	for _, l := range strings.Split(out, "\n") {
		if kv, ok := strings.CutPrefix(strings.TrimSuffix(l, "\r"), guestenvPrefix); ok {
			env = append(env, kv)
		}
	}
	return env
}

// TestGuestEnvOf pins what guestEnvOf reads: a line that starts with the
// whole prefix, and nothing else of that line is changed.
func TestGuestEnvOf(t *testing.T) {
	for _, c := range []struct {
		name string
		in   string
		want []string
	}{
		{"plain", "=== RUN   TestEnv\nguestenv PWD=/x\nguestenv TMPDIR=/tmp\n--- PASS: TestEnv (0.00s)\nPASS\n", []string{"PWD=/x", "TMPDIR=/tmp"}},
		{"no trailing newline", "guestenv PWD=/x", []string{"PWD=/x"}},
		{"empty", "", nil},
		{"empty line", "\n\n", nil},
		{"blank line between", "guestenv PWD=/x\n\nguestenv TMPDIR=/tmp\n", []string{"PWD=/x", "TMPDIR=/tmp"}},
		{"CRLF", "guestenv PWD=/x\r\nguestenv TMPDIR=/tmp\r\n", []string{"PWD=/x", "TMPDIR=/tmp"}},
		{"trailing space kept", "guestenv PWD=/x \n", []string{"PWD=/x "}},
		{"trailing comment kept", "guestenv PWD=/x # c\n", []string{"PWD=/x # c"}},
		{"prefix alone", "guestenv \n", []string{""}},
		{"two words are one variable", "guestenv A=1 B=2\n", []string{"A=1 B=2"}},
		{"a repeat is kept", "guestenv PWD=/x\nguestenv PWD=/x\n", []string{"PWD=/x", "PWD=/x"}},
		{"prefix of the word", "guesten PWD=/x\nguestenvPWD=/x\n", nil},
		{"extension of the word", "guestenvs PWD=/x\nguestenv2 PWD=/x\n", nil},
		{"not at the line start", "  guestenv PWD=/x\nsay guestenv PWD=/x\n", nil},
		{"indented by a tab", "\tguestenv PWD=/x\n", nil},
	} {
		if got := guestEnvOf(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: guestEnvOf = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestHelpEnvNames pins what helpEnvNames reads: the all-caps words after
// the whole guestEnvSentence, up to its period, each once.
func TestHelpEnvNames(t *testing.T) {
	for _, c := range []struct {
		name string
		in   string
		want []string
	}{
		{"the help's sentence", "so time.LoadLocation needs it). " + guestEnvSentence + "\nPWD=<the package directory> and TMPDIR=/tmp, plus ZONEINFO for a\n-trimpath binary; nothing from the host's environment is passed through.\n\nSame seed. MANGOSIM_J " + guestEnvSentence + " OTHER=1.", []string{"PWD", "TMPDIR", "ZONEINFO"}},
		{"at the start, to the end, no period", guestEnvSentence + " PWD=/x\nTMPDIR=/tmp", []string{"PWD", "TMPDIR"}},
		{"sorted", guestEnvSentence + " TMPDIR=/tmp and PWD=/x.", []string{"PWD", "TMPDIR"}},
		{"two words are two names", guestEnvSentence + " PWD=/x TMPDIR=/tmp.", []string{"PWD", "TMPDIR"}},
		{"a repeat is one name", guestEnvSentence + " PWD=/a PWD=/b.", []string{"PWD"}},
		{"an underscore name", guestEnvSentence + " GUEST_ENV=1.", []string{"GUEST_ENV"}},
		{"one capital alone is not a name", guestEnvSentence + " A=1 PWD=/x.", []string{"PWD"}},
		{"lower or mixed case is not a name", guestEnvSentence + " Pwd=/x tmpdir=/tmp Home=/h.", nil},
		{"CRLF", guestEnvSentence + " PWD=/x\r\nTMPDIR=/tmp.\r\n", []string{"PWD", "TMPDIR"}},
		{"trailing space and comment", guestEnvSentence + " PWD=/x TMPDIR=/tmp # c.", []string{"PWD", "TMPDIR"}},
		{"extension of the sentence's start", guestEnvSentence + "x PWD=/x.", []string{"PWD"}},
		{"prefix of the sentence", "The guest's environment is exact PWD=/x.", nil},
		{"the sentence alone", guestEnvSentence, nil},
		{"no sentence", "PWD=/x TMPDIR=/tmp ZONEINFO=/z", nil},
		{"empty", "", nil},
		{"empty lines", "\n\n", nil},
	} {
		if got := helpEnvNames(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: helpEnvNames = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestExecGuestEnv: the guest's environment is exactly the one mangosim exec
// -h names (exec_options.go, "The guest's environment is exactly"): PWD,
// TMPDIR and HOME=/tmp always, ZONEINFO as well for a -trimpath binary with
// a time zone database mounted, and nothing of the host's. The guest reports
// it itself (testdata/exec/guestenv), through the real run, and fails unless
// its home and cache directories can be made. The env map is the whole host
// environment mangosim exec is told of: its HOME and GUESTENV_HOST_ONLY
// reach the guest only by being passed through, which the exact list forbids
// (as would the real process's PATH, HOME, ...). Over the rows, the variables
// the guests got are exactly those the help's sentence names, each way: a
// variable the sentence drops, or one it adds that no guest gets, fails.
func TestExecGuestEnv(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	helpNames := helpEnvNames(execHelp())
	if len(helpNames) == 0 {
		t.Fatalf("mangosim exec -h has no %q sentence", guestEnvSentence)
	}
	// skipped: a row found no time zone database to mount. seen: every
	// variable a guest reported, over the rows.
	skipped := false
	var seen []string
	for _, c := range []struct {
		name   string
		flags  []string // buildTestWasm's go flags
		goroot string   // the GOROOT mangosim exec is told: a real one mounts its zone database
		want   []string // the guest's environment, sorted; pwdHostPaths stands for a binary that keeps the host paths
	}{
		{"no-trimpath", nil, goroot, []string{"HOME=/tmp", pwdHostPaths, "TMPDIR=/tmp"}},
		{"trimpath", []string{"-trimpath"}, goroot, []string{"HOME=/tmp", "PWD=" + execModuleGuestPath("cmd/mangosim/"+guestenvDir), "TMPDIR=/tmp", zoneinfoEnv}},
		{"trimpath, no time zone database", []string{"-trimpath"}, "/nonexistent", []string{"HOME=/tmp", "PWD=" + execModuleGuestPath("cmd/mangosim/"+guestenvDir), "TMPDIR=/tmp"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if slices.Contains(c.want, zoneinfoEnv) && !regularFile(filepath.Join(goroot, "lib", "time", "zoneinfo.zip")) {
				skipped = true
				t.Skipf("no %s to mount", filepath.Join(goroot, "lib", "time", "zoneinfo.zip"))
			}
			// Built from the package directory (buildTestWasm takes dir relative
			// to it); runExec then runs mangosim exec in guestenvDir, as go test
			// -exec does, and leaves the working directory there.
			wasm := buildTestWasm(t, guestenvDir, c.flags...)
			// HOME is a decoy the guest must not get (it gets HOME=/tmp); its
			// value is no /home path, which lint.sh's export scrub refuses in
			// the tree.
			env := map[string]string{"MANGOSIM_SEEDS": "1:1", "GOROOT": c.goroot, "HOME": "/nowhere", "GUESTENV_HOST_ONLY": "1"}
			rc, so, rep := runExec(t, guestenvDir, wasm, env, "-test.v")
			if rc != 0 || len(rep.Tests) != 1 || rep.Tests[0].Name != "TestEnv" {
				t.Fatalf("exit %d, %d tests, want 0 and TestEnv alone\n%s", rc, len(rep.Tests), so)
			}
			// The package directory mangosim exec ran in is the PWD of a binary
			// that keeps the host paths.
			wd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(c.want)
			for i, kv := range want {
				if kv == pwdHostPaths {
					want[i] = "PWD=" + wd
				}
			}
			got := guestEnvOf(so)
			slices.Sort(got)
			var names []string
			for _, kv := range got {
				name, _, _ := strings.Cut(kv, "=")
				names = append(names, name)
				if !slices.Contains(helpNames, name) {
					t.Errorf("the guest gets %s, which mangosim exec -h does not name (%q)", name, helpNames)
				}
			}
			seen = append(seen, names...)
			if !slices.Equal(got, want) {
				t.Errorf("guest environment %q, want exactly %q\n%s", got, want, so)
				return
			}
		})
	}
	// A row that skipped leaves its variables out of seen: the two sets are
	// compared only when every row ran.
	if !skipped {
		slices.Sort(seen)
		if seen = slices.Compact(seen); !slices.Equal(seen, helpNames) {
			t.Errorf("over the rows the guests get %q, mangosim exec -h names %q", seen, helpNames)
		}
	}
}
