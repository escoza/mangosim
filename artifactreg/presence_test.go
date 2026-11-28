package artifactreg

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// runnerPath is where a target's runner test lives, relative to mangosim/: beside
// its check package under its Targets Dir. The runner calls Verify on every
// row of the target, in the module that holds that package (an adapter's own,
// or the root module for targets/pebble), because artifactreg cannot import a
// check package.
func runnerPath(target string) string {
	return filepath.Join(DirOf(target), "check", "artifactreg_test.go")
}

// presenceProblems returns what is wrong, under root (the mangosim directory),
// with the rows of r: a Trace that is not a file, a target with rows and no
// runner test, a runner that does not iterate the target's rows with
// .For("<t>") or never calls artifactreg.Verify(. A target with
// no rows needs nothing. Forgetting a runner is a root test failure, not a
// silent gap (the pattern of knownbug's judgeProblems).
func presenceProblems(root string, r Registry) []string {
	var out []string
	for _, a := range r {
		if fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(a.Trace))); err != nil || !fi.Mode().IsRegular() {
			out = append(out, a.ID+": trace "+strconv.Quote(a.Trace)+" is not a file")
		}
	}
	for _, tg := range Targets {
		if len(r.For(tg.Name)) == 0 {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, runnerPath(tg.Name)))
		switch s := string(src); {
		case err != nil:
			out = append(out, tg.Name+": runner "+runnerPath(tg.Name)+" missing")
		case !strings.Contains(s, `.For("`+tg.Name+`")`):
			out = append(out, tg.Name+": runner does not iterate the registry's .For(\""+tg.Name+"\")")
		case !strings.Contains(s, "artifactreg.Verify("):
			out = append(out, tg.Name+": runner never calls artifactreg.Verify(")
		}
	}
	slices.Sort(out)
	return out
}

// TestPresence: every embedded row has its trace in the tree and its target
// a runner.
func TestPresence(t *testing.T) {
	r, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if p := presenceProblems("..", r); len(p) > 0 {
		t.Errorf("%s", strings.Join(p, "\n"))
	}
}

// TestPresenceFixtures runs presenceProblems on temp trees, one planted
// fault each, so a presence check that stopped checking fails here (the
// real tree would stay green).
func TestPresenceFixtures(t *testing.T) {
	row := good()
	const runner = "package check\n\nfunc TestArtifactReg() {\n\tfor range reg.For(\"pebble\") {\n\t\t_ = artifactreg.Verify(e, nil, nil)\n\t}\n}\n"
	cases := []struct {
		name   string
		trace  bool   // create the trace file
		runner string // runner source; "" = no runner file
		rows   Registry
		want   string // substring of the single problem; "" = none
	}{
		{"complete", true, runner, Registry{row}, ""},
		{"trace missing", false, runner, Registry{row}, "is not a file"},
		{"runner missing", true, "", Registry{row}, "runner targets/pebble/check/artifactreg_test.go missing"},
		{"runner for another target", true, strings.ReplaceAll(runner, `"pebble"`, `"nats"`), Registry{row}, `does not iterate the registry's .For("pebble")`},
		{"runner never verifies", true, strings.ReplaceAll(runner, "Verify(", "Other("), Registry{row}, "never calls artifactreg.Verify("},
		{"no rows needs no runner", false, "", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(rel, data string) {
				p := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.trace {
				write(row.Trace, "trace")
			}
			if c.runner != "" {
				write(runnerPath("pebble"), c.runner)
			}
			got := presenceProblems(root, c.rows)
			switch {
			case c.want == "" && len(got) != 0:
				t.Errorf("unexpected problems: %v", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)):
				t.Errorf("problems = %v, want one containing %q", got, c.want)
			}
		})
	}
	// A trace that is a directory is not a file.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(row.Trace)), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := presenceProblems(root, Registry{row}); !strings.Contains(strings.Join(got, "\n"), "is not a file") {
		t.Errorf("directory as trace: problems = %v", got)
	}
}
