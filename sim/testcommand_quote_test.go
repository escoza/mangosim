package sim

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// shBashWords is the argv bash makes of line, a simple command: line must
// pass `bash -n`, and its words are what `set --` gives.
func shBashWords(t *testing.T, line string) []string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if out, err := exec.Command(bash, "-n", "-c", line).CombinedOutput(); err != nil {
		t.Fatalf("bash -n rejects %q: %v %s", line, err, out)
	}
	out, err := exec.Command(bash, "-c", "set -- "+line+"\nprintf '%s\\0' \"$@\"").Output()
	if err != nil {
		t.Fatalf("bash on %q: %v", line, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// hostileSubtests are subtest names a replay line must carry: a space, a
// single and a double quote, a dollar, a backslash, a tab and the empty name.
var hostileSubtests = []string{"with space", "it's", `q"uote`, "d$ollar", `back\slash`, "tab\there", ""}

// shq round-trips every hostile word and the empty word through bash.
func TestShqRoundTrip(t *testing.T) {
	for _, s := range append([]string{"plain/path.txt"}, hostileSubtests...) {
		if got := shBashWords(t, "x "+shq(s)+" y"); !slices.Equal(got, []string{"x", s, "y"}) {
			t.Errorf("shq(%q) = %s: bash reads %q", s, shq(s), got)
		}
	}
}

// R-3: the go test command of a subtest (the replay line's tail) is valid
// shell for any subtest name, bash reads its -run pattern back as the
// anchored, quoted name, and the pattern selects that name.
func TestTestCommandQuoted(t *testing.T) {
	t.Run("it's", func(t *testing.T) { // the real t.Name(), as go test makes it
		line := "cd /m && MANGOSIM_REPLAY=/m/f " + testCommand(t)
		if out, err := exec.Command("bash", "-n", "-c", line).CombinedOutput(); err != nil {
			t.Errorf("%s: bash -n: %v %s", line, err, out)
		}
	})
	for _, n := range hostileSubtests {
		pat := "^TestA$/^" + regexp.QuoteMeta(n) + "$"
		got := shBashWords(t, testCommand(&recorder{name: "TestA/" + n}))
		if want := []string{"go", "test", "./sim", "-run", pat, "-count=1"}; !slices.Equal(got, want) {
			t.Errorf("subtest %q: bash reads %q, want %q", n, got, want)
			continue
		}
		_, last, _ := strings.Cut(got[4], "/")
		if !regexp.MustCompile(last).MatchString(n) {
			t.Errorf("subtest %q: pattern %q does not select it", n, last)
		}
	}
}

// The package word is quoted too: a test in a directory whose name needs
// quoting gets a go test command bash reads back as that package.
func TestTestCommandQuotesPackage(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(wd, `it's d$ir \b `)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Chdir(dir)
	want := "./sim/" + filepath.Base(dir)
	if got := shBashWords(t, testCommand(&recorder{name: "TestA"})); len(got) != 6 || got[2] != want {
		t.Errorf("bash reads %q, want the package %q third", got, want)
	}
}
