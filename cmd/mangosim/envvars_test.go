package main

import (
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
)

const (
	// envStableHeader and envExperimentalHeader open the two settings
	// blocks of mangosim exec -h (execHelpFmt).
	envStableHeader       = "options:"
	envExperimentalHeader = "experimental options (may change or be removed in any 0.x release):"
	// envDocStable and envDocExperimental are the settings sections of
	// docs/exec.md.
	envDocStable       = "## The settings you will use"
	envDocExperimental = "## Experimental settings"
)

var (
	// envNameRE is a MANGOSIM_ name in a literal or a page. A match that ends
	// in "_" is a bare prefix, the start of a name built at run time; so is a
	// literal whose value ends in the word MANGOSIM or in a complete name and
	// that a "+" follows (envEndsInName).
	envNameRE = regexp.MustCompile(`MANGOSIM_[A-Z0-9_]*`)
	// envRowNameRE is a well-formed envSettings name.
	envRowNameRE = regexp.MustCompile(`^MANGOSIM_[A-Z0-9_]*[A-Z0-9]$`)
	// envHelpEntryRE starts a settings entry of mangosim exec -h.
	envHelpEntryRE = regexp.MustCompile(`^  (MANGOSIM_[A-Z0-9_]+)=`)
	// envDocRowRE is a row of a settings table of docs/exec.md.
	envDocRowRE = regexp.MustCompile("(?m)^\\| `(MANGOSIM_[A-Z0-9_]+)` \\|")
)

// exampleEnvVars are the MANGOSIM_ names the docs may name that are not
// settings of the tool: demo switches that the examples' own tests read.
var exampleEnvVars = []string{"MANGOSIM_DEMO_BUG", "MANGOSIM_FLAKY_DEMO"}

// moduleRoot is mangosim/, the module the tests run in.
func moduleRoot() string { return filepath.Join(testWd, "..", "..") }

func nonTestGo(rel string) bool { return !strings.HasSuffix(rel, "_test.go") }

// codeGo is the non-test Go code that reads settings: envvars.go is the
// table itself, so its literals would count every row as read.
func codeGo(rel string) bool { return nonTestGo(rel) && rel != "cmd/mangosim/envvars.go" }
func testGo(rel string) bool { return strings.HasSuffix(rel, "_test.go") }

// envLiterals scans the string literals of every .go file under root that
// keep accepts (by slash path relative to root), skipping testdata and dot
// directories, and returns each MANGOSIM_ name with the first file that holds
// it, and each name built at run time as "file: literal". A name is built at
// run time when a literal holds a bare prefix (a match ending in "_") that is
// not followed by "*" (MANGOSIM_*_OK is prose), or when a "+" follows a
// literal whose value ends in the word MANGOSIM or in a complete name
// (envEndsInName). Comments are not read. A file the Go scanner cannot read
// is an error, so the scan cannot pass by skipping it.
func envLiterals(root string, keep func(rel string) bool) (names map[string]string, bare []string, err error) {
	names = map[string]string{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if p != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || !keep(rel) {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var serr error
		var s scanner.Scanner
		s.Init(token.NewFileSet().AddFile(rel, -1, len(src)), src, func(pos token.Position, msg string) {
			if serr == nil {
				serr = fmt.Errorf("%s: %s", pos, msg)
			}
		}, 0)
		var prevTok token.Token
		var prevLit string
		for {
			_, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.ADD && prevTok == token.STRING {
				if v, uerr := strconv.Unquote(prevLit); uerr == nil && envEndsInName(v) {
					bare = append(bare, rel+": "+prevLit)
				}
			}
			prevTok, prevLit = tok, lit
			if tok != token.STRING {
				continue
			}
			for _, ix := range envNameRE.FindAllStringIndex(lit, -1) {
				m := lit[ix[0]:ix[1]]
				if strings.HasSuffix(m, "_") {
					if ix[1] < len(lit) && lit[ix[1]] == '*' {
						continue
					}
					bare = append(bare, rel+": "+lit)
					continue
				}
				if _, ok := names[m]; !ok {
					names[m] = rel
				}
			}
		}
		return serr
	})
	return names, bare, err
}

// envEndsInName reports whether v, the value of a string literal, ends in the
// word MANGOSIM or in a complete MANGOSIM_ name, so that a "+" after the
// literal builds a name at run time. A value that ends in a bare prefix is not
// reported here: the prefix report already names it.
func envEndsInName(v string) bool {
	if strings.HasSuffix(v, "MANGOSIM") {
		return true
	}
	ix := envNameRE.FindAllStringIndex(v, -1)
	if len(ix) == 0 {
		return false
	}
	last := ix[len(ix)-1]
	return last[1] == len(v) && !strings.HasSuffix(v, "_")
}

// envVarProblems checks the table on its own (names well formed, unique and
// sorted, a known tier, a one-line doc, a known exec use) and against found,
// the names the code holds (both directions), and names every bare prefix.
func envVarProblems(table []envSetting, found map[string]string, bare []string) []string {
	var probs []string
	for _, b := range bare {
		probs = append(probs, "a MANGOSIM_ name built at run time (write the whole name in one literal and add it to envSettings): "+b)
	}
	seen := map[string]bool{}
	for i, v := range table {
		if !envRowNameRE.MatchString(v.name) {
			probs = append(probs, fmt.Sprintf("envSettings row %d: name %q is not MANGOSIM_ and upper-case words", i, v.name))
		}
		if seen[v.name] {
			probs = append(probs, v.name+": listed twice in envSettings")
		}
		seen[v.name] = true
		if i > 0 && table[i-1].name >= v.name {
			probs = append(probs, fmt.Sprintf("envSettings is not sorted by name: %s after %s", v.name, table[i-1].name))
		}
		if v.tier != envStable && v.tier != envExperimental && v.tier != envInternal {
			probs = append(probs, fmt.Sprintf("%s: tier %q is not stable, experimental or internal", v.name, v.tier))
		}
		if v.exec != execReads && v.exec != execWarns && v.exec != execUnknown && v.exec != execQuiet {
			probs = append(probs, fmt.Sprintf("%s: exec use %q is not reads, warns, unknown or quiet: say what mangosim exec does with the setting", v.name, v.exec))
		}
		if strings.TrimSpace(v.doc) == "" || strings.Contains(v.doc, "\n") {
			probs = append(probs, v.name+": doc must be one non-empty line")
		}
		if _, ok := found[v.name]; !ok {
			probs = append(probs, v.name+": in envSettings, but no non-test Go code names it (remove the row)")
		}
	}
	for _, n := range sortedKeys(found) {
		if !seen[n] {
			probs = append(probs, fmt.Sprintf("%s (%s): not in envSettings (cmd/mangosim/envvars.go): add it with its tier", n, found[n]))
		}
	}
	return probs
}

// TestCodeGo: the scan of the code that reads settings leaves out the
// table file and the tests, and nothing else.
func TestCodeGo(t *testing.T) {
	for rel, want := range map[string]bool{
		"cmd/mangosim/envvars.go":      false,
		"cmd/mangosim/envvars_test.go": false,
		"cmd/mangosim/exec_test.go":    false,
		"cmd/mangosim/exec.go":         true,
		"cmd/mangosim/stable.go":       true,
		"sim/envvars.go":               true,
	} {
		if got := codeGo(rel); got != want {
			t.Errorf("codeGo(%q) = %v, want %v", rel, got, want)
		}
	}
}

// TestEnvVars: envSettings is exactly the MANGOSIM_ names in string literals of
// the module's non-test Go code other than the table (codeGo).
func TestEnvVars(t *testing.T) {
	found, bare, err := envLiterals(moduleRoot(), codeGo)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatalf("no MANGOSIM_ literal under %s: the scan read nothing", moduleRoot())
	}
	table := envSettings
	if exporttree.Exported(t) {
		table = shippedEnvRows(t, envSettings, found)
	}
	for _, p := range envVarProblems(table, found, bare) {
		t.Error(p)
	}
}

// shippedEnvRows returns table without the internal-tier rows that no code
// in found names. Only the export tree calls it: the export leaves out lab/
// (scripts/export-deny.txt), where the only readers of some internal
// settings live, so such a row is unshipped there, while in the private tree
// it is stale. A stable or experimental row stays judged: the public tool
// must read every setting it documents.
func shippedEnvRows(t testing.TB, table []envSetting, found map[string]string) []envSetting {
	var kept []envSetting
	for _, v := range table {
		if _, ok := found[v.name]; !ok && v.tier == envInternal {
			t.Logf("unshipped: %s (internal; its readers are not in the export)", v.name)
			continue
		}
		kept = append(kept, v)
	}
	return kept
}

// TestShippedEnvRows: shippedEnvRows drops an internal row that no code
// names (the first and the last row), and keeps an internal row some code
// names and every stable or experimental row, named or not.
func TestShippedEnvRows(t *testing.T) {
	table := []envSetting{
		{"MANGOSIM_GONE", envInternal, "x", execReads, ""},
		{"MANGOSIM_NAMED", envInternal, "x", execReads, ""},
		{"MANGOSIM_STABLE", envStable, "x", execReads, ""},
		{"MANGOSIM_EXP", envExperimental, "x", execReads, ""},
		{"MANGOSIM_GONE2", envInternal, "x", execReads, ""},
	}
	found := map[string]string{"MANGOSIM_NAMED": "a.go"}
	got := shippedEnvRows(t, table, found)
	if want := table[1:4]; !slices.Equal(got, want) {
		t.Errorf("shippedEnvRows = %v, want %v", got, want)
	}
}

// TestEnvVarsFixtures: one row per class TestEnvVars must catch, over small
// source trees.
func TestEnvVarsFixtures(t *testing.T) {
	a := []envSetting{{"MANGOSIM_A", envStable, "a", execReads, ""}}
	// ab lists both names of the two-name literals below, so a row reports the
	// run-time name and nothing else.
	ab := []envSetting{{"MANGOSIM_A", envStable, "a", execReads, ""}, {"MANGOSIM_B", envStable, "b", execReads, ""}}
	// concatMsg is the problem envVarProblems reports for a name built at run
	// time; the concatenation rows below want the whole line.
	const concatMsg = "a MANGOSIM_ name built at run time (write the whole name in one literal and add it to envSettings): "
	rows := []struct {
		name    string
		files   map[string]string // slash path -> content
		table   []envSetting
		wantErr bool   // the scan itself must fail
		want    string // a substring of the one problem; "" = none
		exact   bool   // want is the whole problem list: exactly one entry equal to it
	}{
		{"clean", map[string]string{"a.go": `package p; var _ = getenv("MANGOSIM_A")`}, a, false, "", false},
		{"raw string", map[string]string{"a.go": "package p; var _ = `x MANGOSIM_A y`"}, a, false, "", false},
		{"crlf source", map[string]string{"a.go": "package p\r\nvar _ = \"MANGOSIM_A\"\r\n"}, a, false, "", false},
		{"overlay dir is read", map[string]string{"_overlay/a.go": `package p; var _ = "MANGOSIM_A="`}, a, false, "", false},
		{"unlisted setting", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM_NEW"}`}, a, false, "MANGOSIM_NEW (a.go): not in envSettings", false},
		{"row no code names", map[string]string{"a.go": `package p`}, a, false, "MANGOSIM_A: in envSettings, but no non-test Go code", false},
		{"comment only", map[string]string{"a.go": "package p\n// MANGOSIM_A\n"}, a, false, "MANGOSIM_A: in envSettings, but no", false},
		{"test file only", map[string]string{"a_test.go": `package p; var _ = "MANGOSIM_A"`}, a, false, "MANGOSIM_A: in envSettings, but no", false},
		{"testdata only", map[string]string{"testdata/a.go": `package p; var _ = "MANGOSIM_A"`}, a, false, "MANGOSIM_A: in envSettings, but no", false},
		{"dot dir only", map[string]string{".x/a.go": `package p; var _ = "MANGOSIM_A"`}, a, false, "MANGOSIM_A: in envSettings, but no", false},
		{"not a .go file", map[string]string{"a.sh": `MANGOSIM_A=1`, "a.go.txt": `"MANGOSIM_A"`}, a, false, "MANGOSIM_A: in envSettings, but no", false},
		{"directory named x.go", map[string]string{"x.go/a.go": `package p; var _ = "MANGOSIM_A"`}, a, false, "", false},
		{"concatenation", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM_" + x}`}, a, false, `built at run time (write the whole name in one literal and add it to envSettings): a.go: "MANGOSIM_"`, false},
		{"concatenated suffix", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM_ENV_" + x}`}, a, false, `a.go: "MANGOSIM_ENV_"`, false},
		{"sprintf", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", f("MANGOSIM_%s")}`}, a, false, `a.go: "MANGOSIM_%s"`, false},
		{"prose pattern", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A, no MANGOSIM_*_OK excuses it"`}, a, false, "", false},
		{"lower case", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "mangosim_b"}`}, a, false, "", false},
		{"scan error", map[string]string{"a.go": "package p; var _ = \"MANGOSIM_A\n"}, a, true, "", false},
		{"unsorted", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM_B"}`}, []envSetting{{"MANGOSIM_B", envStable, "b", execReads, ""}, {"MANGOSIM_A", envStable, "a", execReads, ""}}, false, "not sorted by name: MANGOSIM_A after MANGOSIM_B", false},
		{"twice", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{a[0], a[0]}, false, "MANGOSIM_A: listed twice", false},
		{"empty doc", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A", envStable, " ", execReads, ""}}, false, "MANGOSIM_A: doc must be one non-empty line", false},
		{"two-line doc", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A", envStable, "a\nb", execReads, ""}}, false, "MANGOSIM_A: doc must be one non-empty line", false},
		{"empty tier", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A", "", "a", execReads, ""}}, false, `MANGOSIM_A: tier "" is not`, false},
		{"tier extension", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A", "stable2", "a", execReads, ""}}, false, `tier "stable2" is not`, false},
		// The exec use must be said: a new row without one fails here, and
		// so does one whose word is no execUse.
		{"empty exec use", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A", envStable, "a", "", ""}}, false, `MANGOSIM_A: exec use "" is not`, false},
		{"exec use not a word", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A", envStable, "a", "used", ""}}, false, `MANGOSIM_A: exec use "used" is not`, false},
		{"name trailing space", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A ", envStable, "a", execReads, ""}}, false, `name "MANGOSIM_A " is not`, false},
		{"name two words", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A MANGOSIM_B", envStable, "a", execReads, ""}}, false, `name "MANGOSIM_A MANGOSIM_B" is not`, false},
		{"name bare prefix", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_", envStable, "a", execReads, ""}, a[0]}, false, `name "MANGOSIM_" is not`, false},
		{"name with comment", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"`}, []envSetting{{"MANGOSIM_A # x", envStable, "a", execReads, ""}}, false, `name "MANGOSIM_A # x" is not`, false},
		// A "+" after a literal that ends in the word MANGOSIM or a complete
		// name builds a name at run time; want is the whole problem line, and
		// the scan must report exactly it.
		{"word then plus", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM" + "_B"}`}, a, false, concatMsg + `a.go: "MANGOSIM"`, true},
		{"word at end then plus", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "use MANGOSIM" + "_B"}`}, a, false, concatMsg + `a.go: "use MANGOSIM"`, true},
		{"raw word then plus", map[string]string{"a.go": "package p; var _ = []string{\"MANGOSIM_A\", `MANGOSIM` + \"_B\"}"}, a, false, concatMsg + "a.go: `MANGOSIM`", true},
		{"name then plus", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A" + x`}, a, false, concatMsg + `a.go: "MANGOSIM_A"`, true},
		{"name then plus no space", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A"+x`}, a, false, concatMsg + `a.go: "MANGOSIM_A"`, true},
		{"name then plus across lines", map[string]string{"a.go": "package p\nvar _ = \"MANGOSIM_A\" +\n\tx\n"}, a, false, concatMsg + `a.go: "MANGOSIM_A"`, true},
		{"two names then plus", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A MANGOSIM_B" + x`}, ab, false, concatMsg + `a.go: "MANGOSIM_A MANGOSIM_B"`, true},
		{"two names joined then plus", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A=MANGOSIM_B" + x`}, ab, false, concatMsg + `a.go: "MANGOSIM_A=MANGOSIM_B"`, true},
		{"two names, last not at end", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A MANGOSIM_B=" + x`}, ab, false, "", false},
		{"name then word then plus", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM_B, see MANGOSIM" + x}`}, ab, false, concatMsg + `a.go: "MANGOSIM_B, see MANGOSIM"`, true},
		{"name then equals", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A=" + v`}, a, false, "", false},
		{"name then space", map[string]string{"a.go": `package p; var _ = "MANGOSIM_A " + v`}, a, false, "", false},
		{"name then comma", map[string]string{"a.go": `package p; var _ = f("MANGOSIM_A", x+y)`}, a, false, "", false},
		{"plus before name", map[string]string{"a.go": `package p; var _ = x + "MANGOSIM_A"`}, a, false, "", false},
		{"longer word", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIMX" + y}`}, a, false, "", false},
		{"lower case word", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "mangosim" + y}`}, a, false, "", false},
		{"bare prefix then plus", map[string]string{"a.go": `package p; var _ = []string{"MANGOSIM_A", "MANGOSIM_" + y}`}, a, false, concatMsg + `a.go: "MANGOSIM_"`, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			dir := t.TempDir()
			for p, c := range r.files {
				fp := filepath.Join(dir, filepath.FromSlash(p))
				if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(fp, []byte(c), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			found, bare, err := envLiterals(dir, nonTestGo)
			if r.wantErr {
				if err == nil {
					t.Fatalf("scan error not reported; found %v", found)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			probs := envVarProblems(r.table, found, bare)
			if r.want == "" {
				if len(probs) != 0 {
					t.Fatalf("want no problem, got %q", probs)
				}
				return
			}
			if r.exact {
				if len(probs) != 1 || probs[0] != r.want {
					t.Fatalf("want exactly one problem %q, got %q", r.want, probs)
				}
				return
			}
			if len(probs) == 0 || !strings.Contains(strings.Join(probs, "\n"), r.want) {
				t.Fatalf("want a problem with %q, got %q", r.want, probs)
			}
		})
	}
}

// TestEnvLiteralsErrors: a file or directory envLiterals cannot read is an
// error naming it, so the scan cannot pass by skipping it (R28). The
// filepath.Rel error it returns cannot be reached: Rel(root, p) fails when
// one path is relative and the other absolute, or when root needs ".." beyond
// p to reach it, and WalkDir hands the callback root (cleaned) joined with
// names below it, so p has root's form and root is a prefix of p.
func TestEnvLiteralsErrors(t *testing.T) {
	ok := `package p; var _ = "MANGOSIM_A"`
	rows := []struct {
		name  string
		setup func(t *testing.T, dir string) string // returns the root to scan
		want  string                                // a substring of the error; "" = no error
	}{
		{"clean", func(t *testing.T, dir string) string {
			mustWrite(t, filepath.Join(dir, "a.go"), ok)
			return dir
		}, ""},
		{"root does not exist", func(t *testing.T, dir string) string {
			return filepath.Join(dir, "missing")
		}, "missing"},
		{"root is a file", func(t *testing.T, dir string) string {
			mustWrite(t, filepath.Join(dir, "a.go"), ok)
			return filepath.Join(dir, "a.go")
		}, ""},
		{"dangling symlink named x.go", func(t *testing.T, dir string) string {
			mustWrite(t, filepath.Join(dir, "a.go"), ok)
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "x.go")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "x.go"},
		{"dangling symlink in a subdirectory", func(t *testing.T, dir string) string {
			if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "sub", "x.go")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "x.go"},
		{"dangling symlink not named .go", func(t *testing.T, dir string) string {
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "x.txt")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, ""},
		{"dangling symlink in testdata", func(t *testing.T, dir string) string {
			if err := os.MkdirAll(filepath.Join(dir, "testdata"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "testdata", "x.go")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, ""},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			_, _, err := envLiterals(r.setup(t, t.TempDir()), nonTestGo)
			if r.want == "" {
				if err != nil {
					t.Fatalf("unexpected error %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), r.want) {
				t.Fatalf("error %v, want one naming %q", err, r.want)
			}
		})
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// envHelpBlock returns the names that start an entry of the settings block
// under header in mangosim exec -h: the block runs from the header line to the
// first non-empty line that is not indented. A header missing or given twice,
// or a block with no entry, is an error.
func envHelpBlock(help, header string) ([]string, error) {
	lines := strings.Split(help, "\n")
	at := -1
	for i, l := range lines {
		if l == header {
			if at >= 0 {
				return nil, fmt.Errorf("help header %q appears twice", header)
			}
			at = i
		}
	}
	if at < 0 {
		return nil, fmt.Errorf("help has no line %q", header)
	}
	var names []string
	for _, l := range lines[at+1:] {
		if l != "" && !strings.HasPrefix(l, " ") {
			break
		}
		if m := envHelpEntryRE.FindStringSubmatch(l); m != nil {
			names = append(names, m[1])
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("help block %q has no MANGOSIM_ entry", header)
	}
	return names, nil
}

// mdSection returns the text of the section that starts at the line
// heading, up to the next "## " heading; a heading missing or given twice
// is an error.
func mdSection(page, heading string) (string, error) {
	var b strings.Builder
	n, in := 0, false
	for _, l := range strings.SplitAfter(page, "\n") {
		if strings.HasPrefix(l, "## ") {
			in = strings.TrimRight(l, "\n") == heading
			if in {
				n++
			}
			continue
		}
		if in {
			b.WriteString(l)
		}
	}
	if n != 1 {
		return "", fmt.Errorf("%d sections %q, want 1", n, heading)
	}
	return b.String(), nil
}

// envDocInput is what TestEnvVarsDocumented compares envSettings with.
type envDocInput struct {
	help     string            // mangosim exec -h
	execPage string            // docs/exec.md
	pages    map[string]string // user pages (docs/**/*.md except docs/internal, README.md) by path
	execRead map[string]string // MANGOSIM_ names in literals of cmd/mangosim/exec*.go, with a file
	examples map[string]string // MANGOSIM_ names in literals of the examples' _test.go files
}

// envDocProblems: every stable setting starts an entry of the help's
// options block and a row of exec.md's settings table; each entry and row
// of the two help blocks and the two exec.md tables has the tier of its
// block; every experimental setting mangosim exec reads starts an entry of the
// experimental block; no internal name is in the help or exec.md; every
// MANGOSIM_ name of a user page is a table row or an example's demo switch.
func envDocProblems(table []envSetting, in envDocInput) []string {
	var probs []string
	tier := map[string]envTier{}
	for _, v := range table {
		tier[v.name] = v.tier
	}
	stableHelp, err1 := envHelpBlock(in.help, envStableHeader)
	expHelp, err2 := envHelpBlock(in.help, envExperimentalHeader)
	stableDoc, err3 := mdSection(in.execPage, envDocStable)
	expDoc, err4 := mdSection(in.execPage, envDocExperimental)
	for _, err := range []error{err1, err2, err3, err4} {
		if err != nil {
			probs = append(probs, err.Error())
		}
	}
	if len(probs) > 0 {
		return probs
	}
	stableRows := envDocRowRE.FindAllStringSubmatch(stableDoc, -1)
	expRows := envDocRowRE.FindAllStringSubmatch(expDoc, -1)
	inSet := func(names []string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	rowNames := func(rows [][]string) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r[1])
		}
		return out
	}
	blocks := []struct {
		where string
		names []string
		want  envTier
	}{
		{"mangosim exec -h " + envStableHeader, stableHelp, envStable},
		{"mangosim exec -h " + envExperimentalHeader, expHelp, envExperimental},
		{"docs/exec.md " + envDocStable, rowNames(stableRows), envStable},
		{"docs/exec.md " + envDocExperimental, rowNames(expRows), envExperimental},
	}
	for _, b := range blocks {
		for _, n := range b.names {
			if tier[n] != b.want {
				probs = append(probs, fmt.Sprintf("%s lists %s, which envSettings has as %q, not %s", b.where, n, tier[n], b.want))
			}
		}
	}
	sh, sd, eh := inSet(stableHelp), inSet(rowNames(stableRows)), inSet(expHelp)
	for _, v := range table {
		switch v.tier {
		case envStable:
			if !sh[v.name] {
				probs = append(probs, v.name+": stable, but no entry in mangosim exec -h "+envStableHeader)
			}
			if !sd[v.name] {
				probs = append(probs, v.name+": stable, but no row in docs/exec.md "+envDocStable)
			}
		case envExperimental:
			if f, ok := in.execRead[v.name]; ok && !eh[v.name] {
				probs = append(probs, fmt.Sprintf("%s: experimental and read by mangosim exec (%s), but no entry in mangosim exec -h %s", v.name, f, envExperimentalHeader))
			}
		case envInternal:
			for where, text := range map[string]string{"mangosim exec -h": in.help, "docs/exec.md": in.execPage} {
				for _, m := range envNameRE.FindAllString(text, -1) {
					if m == v.name {
						probs = append(probs, v.name+": internal, but "+where+" names it")
						break
					}
				}
			}
		}
	}
	for _, p := range sortedKeys(in.pages) {
		for _, m := range envNameRE.FindAllString(in.pages[p], -1) {
			if strings.HasSuffix(m, "_") {
				continue // MANGOSIM_*_OK and the like
			}
			if _, ok := tier[m]; !ok {
				if _, ok := in.examples[m]; !ok || !inSet(exampleEnvVars)[m] {
					probs = append(probs, fmt.Sprintf("%s names %s: not a setting in envSettings, nor a demo switch of an example's test", p, m))
				}
			}
		}
	}
	return probs
}

// envDocPages returns the user doc pages the docs scan reads, keyed by their
// slash path under root: README.md and every page under docs/ (`*.md` in any
// case), at any depth (docs/guide/ holds the guide chapters), except
// docs/internal, which is not user documentation and says so. No page under
// docs/ is an error: the scan would pass on nothing.
func envDocPages(root string) (map[string]string, error) {
	pages := map[string]string{}
	read := func(rel string) error {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		pages[rel] = string(b)
		return nil
	}
	if err := read("README.md"); err != nil {
		return nil, err
	}
	docs := filepath.Join(root, "docs")
	err := filepath.WalkDir(docs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir() && rel == "docs/internal":
			return filepath.SkipDir
		case d.IsDir() || !strings.EqualFold(filepath.Ext(rel), ".md"):
			return nil
		}
		return read(rel)
	})
	if err != nil {
		return nil, err
	}
	if len(pages) < 2 {
		return nil, fmt.Errorf("no docs/**/*.md under %s", root)
	}
	return pages, nil
}

// TestEnvDocPages pins the walk: a page in a subdirectory is read, and so
// is README.md; docs/internal and non-markdown files are not. The extension
// is matched in any case (docs/foo.MD is read); a name that only extends or
// shortens `.md`, or has no dot, is not a page. Only that one directory is skipped: a
// directory named internal somewhere else under docs/, a name that extends
// docs/internal, and a file named docs/internal do not stop the walk.
func TestEnvDocPages(t *testing.T) {
	write := func(root, rel, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	write(root, "README.md", "readme")
	write(root, "docs/top.md", "top")
	write(root, "docs/guide/ch.md", "MANGOSIM_NOPE=1")
	write(root, "docs/guide/deep/er.md", "deeper")
	write(root, "docs/guide/internal/x.md", "a guide page in a directory named internal")
	write(root, "docs/guide/docs/internal/x.md", "a guide page in a directory whose path ends in docs/internal")
	write(root, "docs/internalx/x.md", "extends the skipped name")
	write(root, "docs/Internal/x.md", "the skipped name in another case")
	write(root, "docs/internal/record.md", "MANGOSIM_INTERNAL_ONLY")
	write(root, "docs/internal/sub/x.md", "MANGOSIM_INTERNAL_ONLY")
	write(root, "docs/notes.txt", "not markdown")
	write(root, "docs/foo.MD", "an upper-case extension")
	write(root, "docs/notes.mdx", "extends .md")
	write(root, "docs/notes.m", "a prefix of .md")
	write(root, "docs/md", "no dot before md")
	pages, err := envDocPages(root)
	if err != nil {
		t.Fatal(err)
	}
	got := sortedKeys(pages)
	want := []string{
		"README.md",
		"docs/Internal/x.md",
		"docs/foo.MD",
		"docs/guide/ch.md",
		"docs/guide/deep/er.md",
		"docs/guide/docs/internal/x.md",
		"docs/guide/internal/x.md",
		"docs/internalx/x.md",
		"docs/top.md",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("envDocPages = %v, want %v", got, want)
	}
	if pages["docs/guide/ch.md"] != "MANGOSIM_NOPE=1" {
		t.Errorf("the subdirectory page was not read whole: %q", pages["docs/guide/ch.md"])
	}

	// A file named docs/internal is not the directory: skipping the rest of
	// docs/ after it (what SkipDir on a file means) would miss the pages
	// that sort after it.
	fileRoot := t.TempDir()
	write(fileRoot, "README.md", "r")
	write(fileRoot, "docs/internal", "a file, not the directory")
	write(fileRoot, "docs/aa.md", "sorts before it")
	write(fileRoot, "docs/zz.md", "sorts after it")
	pages, err = envDocPages(fileRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sortedKeys(pages), []string{"README.md", "docs/aa.md", "docs/zz.md"}; !slices.Equal(got, want) {
		t.Errorf("envDocPages with a file named docs/internal = %v, want %v: the walk goes on past it", got, want)
	}

	// Fail closed: no README, or nothing under docs/.
	empty := t.TempDir()
	if _, err := envDocPages(empty); err == nil {
		t.Error("envDocPages on a root with no README.md: nil error")
	}
	if err := os.WriteFile(filepath.Join(empty, "README.md"), []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := envDocPages(empty); err == nil {
		t.Error("envDocPages on a root with no docs/: nil error")
	}
}

// TestEnvVarsDocumented ties envSettings to mangosim exec -h and the docs.
func TestEnvVarsDocumented(t *testing.T) {
	root := moduleRoot()
	page := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	pages, err := envDocPages(root)
	if err != nil {
		t.Fatal(err)
	}
	in := envDocInput{help: execHelp(), execPage: page("docs/exec.md"), pages: pages}
	if in.execRead, _, err = envLiterals(testWd, func(rel string) bool {
		return !strings.Contains(rel, "/") && strings.HasPrefix(rel, "exec") && nonTestGo(rel)
	}); err != nil {
		t.Fatal(err)
	}
	if in.examples, _, err = envLiterals(filepath.Join(root, "examples"), testGo); err != nil {
		t.Fatal(err)
	}
	if len(in.execRead) == 0 || len(in.examples) == 0 {
		t.Fatalf("empty scan: exec files %d names, example tests %d names", len(in.execRead), len(in.examples))
	}
	for _, p := range envDocProblems(envSettings, in) {
		t.Error(p)
	}
}

// TestEnvVarsDocumentedFixtures: one row per class TestEnvVarsDocumented
// must catch, and the malformed shapes of the help and page parsers.
func TestEnvVarsDocumentedFixtures(t *testing.T) {
	table := []envSetting{
		{"MANGOSIM_E", envExperimental, "e", execReads, ""},
		{"MANGOSIM_F", envExperimental, "f: mangosim exec does not read it", execReads, ""},
		{"MANGOSIM_G", envExperimental, "g", execReads, ""},
		{"MANGOSIM_I", envInternal, "i", execReads, ""},
		{"MANGOSIM_S", envStable, "s", execReads, ""},
		{"MANGOSIM_T", envStable, "t", execReads, ""},
	}
	help := "usage\n\n" + envStableHeader + "\n\n  MANGOSIM_S=X    s\n               more\n  MANGOSIM_T=1    t\n\n" + envExperimentalHeader + "\n\n  MANGOSIM_E=X    e\n  MANGOSIM_G=1    g\n\nClasses\n"
	page := "# exec\n\n" + envDocStable + "\n\n| variable | x |\n|---|---|\n| `MANGOSIM_S` | s |\n| `MANGOSIM_T` | t |\n\n" + envDocExperimental + "\n\n| `MANGOSIM_E` | e |\n\n## Limits\n"
	base := func() envDocInput {
		return envDocInput{help: help, execPage: page, pages: map[string]string{"README.md": "MANGOSIM_S, MANGOSIM_*_OK, MANGOSIM_DEMO_BUG"},
			execRead: map[string]string{"MANGOSIM_E": "exec.go", "MANGOSIM_G": "exec_x.go", "MANGOSIM_S": "exec.go"}, examples: map[string]string{"MANGOSIM_DEMO_BUG": "examples/x_test.go"}}
	}
	rows := []struct {
		name string
		edit func(*envDocInput)
		want string // a substring of a problem; "" = none
	}{
		{"clean", func(*envDocInput) {}, ""},
		{"stable gone from help", func(in *envDocInput) { in.help = strings.Replace(in.help, "  MANGOSIM_S=X    s\n", "", 1) }, "MANGOSIM_S: stable, but no entry in mangosim exec -h options:"},
		{"stable moved to experimental block", func(in *envDocInput) {
			in.help = strings.Replace(strings.Replace(in.help, "  MANGOSIM_S=X    s\n", "  MANGOSIM_X=1 x\n", 1), "  MANGOSIM_E=X", "  MANGOSIM_S=X  s\n  MANGOSIM_E=X", 1)
		}, "experimental options (may change or be removed in any 0.x release): lists MANGOSIM_S"},
		{"experimental in stable block", func(in *envDocInput) {
			in.help = strings.Replace(in.help, "  MANGOSIM_S=X", "  MANGOSIM_E=X  e\n  MANGOSIM_S=X", 1)
		}, "options: lists MANGOSIM_E"},
		{"experimental exec setting not in help", func(in *envDocInput) { in.help = strings.Replace(in.help, "  MANGOSIM_E=X    e\n", "", 1) }, "MANGOSIM_E: experimental and read by mangosim exec (exec.go)"},
		{"experimental not read by exec may be absent", func(in *envDocInput) {
			in.help = strings.Replace(in.help, "  MANGOSIM_E=X    e\n", "", 1)
			delete(in.execRead, "MANGOSIM_E")
		}, ""},
		{"stable gone from exec.md", func(in *envDocInput) { in.execPage = strings.Replace(in.execPage, "| `MANGOSIM_S` | s |\n", "", 1) }, "MANGOSIM_S: stable, but no row in docs/exec.md"},
		{"stable moved in exec.md", func(in *envDocInput) {
			in.execPage = strings.Replace(strings.Replace(in.execPage, "| `MANGOSIM_S` | s |\n", "", 1), "| `MANGOSIM_E` | e |", "| `MANGOSIM_S` | s |\n| `MANGOSIM_E` | e |", 1)
		}, "docs/exec.md ## Experimental settings lists MANGOSIM_S"},
		{"internal in help", func(in *envDocInput) { in.help = strings.Replace(in.help, "more", "more MANGOSIM_I", 1) }, "MANGOSIM_I: internal, but mangosim exec -h names it"},
		{"internal in exec.md", func(in *envDocInput) { in.execPage += "MANGOSIM_I\n" }, "MANGOSIM_I: internal, but docs/exec.md names it"},
		{"unknown name in a guide page", func(in *envDocInput) { in.pages["docs/guide/x.md"] = "`MANGOSIM_NOPE=1`" }, "docs/guide/x.md names MANGOSIM_NOPE"},
		{"unknown name in a page", func(in *envDocInput) { in.pages["docs/x.md"] = "`MANGOSIM_NOPE=1`" }, "docs/x.md names MANGOSIM_NOPE"},
		{"page name extends a row", func(in *envDocInput) { in.pages["docs/x.md"] = "MANGOSIM_SX" }, "docs/x.md names MANGOSIM_SX"},
		{"demo switch no example reads", func(in *envDocInput) { delete(in.examples, "MANGOSIM_DEMO_BUG") }, "README.md names MANGOSIM_DEMO_BUG"},
		{"example name not in the demo list", func(in *envDocInput) { in.pages["docs/x.md"] = "MANGOSIM_U"; in.examples["MANGOSIM_U"] = "x_test.go" }, "docs/x.md names MANGOSIM_U"},
		{"help header missing", func(in *envDocInput) { in.help = strings.Replace(in.help, envStableHeader+"\n", "", 1) }, `help has no line "options:"`},
		{"help header trailing space", func(in *envDocInput) {
			in.help = strings.Replace(in.help, envStableHeader+"\n", envStableHeader+" \n", 1)
		}, `help has no line "options:"`},
		{"help header crlf", func(in *envDocInput) {
			in.help = strings.Replace(in.help, envStableHeader+"\n", envStableHeader+"\r\n", 1)
		}, `help has no line "options:"`},
		{"help header twice", func(in *envDocInput) { in.help += envStableHeader + "\n" }, `"options:" appears twice`},
		{"help block empty", func(in *envDocInput) {
			in.help = strings.Replace(in.help, "  MANGOSIM_E=X    e\n  MANGOSIM_G=1    g\n", "", 1)
		}, "has no MANGOSIM_ entry"},
		{"exec.md section missing", func(in *envDocInput) {
			in.execPage = strings.Replace(in.execPage, envDocExperimental, "## Experimental", 1)
		}, `0 sections "## Experimental settings"`},
		{"exec.md section extended", func(in *envDocInput) {
			in.execPage = strings.Replace(in.execPage, envDocExperimental, envDocExperimental+" # x", 1)
		}, `0 sections "## Experimental settings"`},
		{"exec.md section twice", func(in *envDocInput) { in.execPage += envDocStable + "\n" }, `2 sections "## The settings you will use"`},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			in := base()
			r.edit(&in)
			probs := envDocProblems(table, in)
			if r.want == "" {
				if len(probs) != 0 {
					t.Fatalf("want no problem, got %q", probs)
				}
				return
			}
			if !strings.Contains(strings.Join(probs, "\n"), r.want) {
				t.Fatalf("want a problem with %q, got %q", r.want, probs)
			}
		})
	}
	if !sort.StringsAreSorted(exampleEnvVars) {
		t.Errorf("exampleEnvVars not sorted: %v", exampleEnvVars)
	}
}
