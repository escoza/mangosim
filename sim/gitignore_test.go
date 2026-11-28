package sim

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// put writes a file of content s with mode 0o644, and makes the directories it needs.
func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitignoreDirs are the two roots a row's paths hang off: mod, the root of the module
// a sweep runs in, and other, a directory that has nothing to do with it.
type gitignoreDirs struct{ mod, other string }

const pathSlash = string(filepath.Separator)

// TestSweepGitignore: a sweep's .gitignore of "*" goes into its output
// directory only while that directory is the module's own mangosim-out
// (defaultOut), the one the sweep names by itself. The rows sit on that
// comparison from both sides and on each of its two paths: the directory
// itself, in the forms a shell can pass it in, and the module root in its
// forms; then the directory's parent, a child, a prefix, an extension and
// another sibling, the same name under another parent, an empty Out, and
// another directory as the root. A directory that is not the module's own is
// left as it was, not even made. Each row has its own directories, so the
// order of the rows does not matter.
func TestSweepGitignore(t *testing.T) {
	module := func(d gitignoreDirs) string { return d.mod }
	own := func(d gitignoreDirs) string { return filepath.Join(d.mod, "mangosim-out") }
	far := func(d gitignoreDirs) string { return filepath.Join(d.other, "mangosim-out") }
	under := func(s string) func(gitignoreDirs) string {
		return func(d gitignoreDirs) string { return filepath.Join(d.mod, s) }
	}
	slashed := func(f func(gitignoreDirs) string) func(gitignoreDirs) string {
		return func(d gitignoreDirs) string { return f(d) + pathSlash }
	}
	// A row names the module root the sweep is told of (root), the output
	// directory (out) and the working directory while it runs (chdir; nil =
	// this package's). before and want are the .gitignore the output directory
	// holds before and after ("" = none).
	for _, c := range []struct {
		name   string
		root   func(gitignoreDirs) string
		out    func(gitignoreDirs) string
		chdir  func(gitignoreDirs) string
		before string
		want   string
	}{
		{name: "the module's mangosim-out", root: module, out: own, want: "*\n"},
		{name: "the module's mangosim-out, trailing slash", root: module, out: slashed(own), want: "*\n"},
		{name: "the module's mangosim-out, unclean", root: module, out: func(d gitignoreDirs) string {
			return d.mod + pathSlash + "x" + pathSlash + ".." + pathSlash + "mangosim-out" + pathSlash + "."
		}, want: "*\n"},
		{name: "the module's mangosim-out with the user's .gitignore", root: module, out: own, before: "keep/\n", want: "keep/\n"},
		{name: "the module's mangosim-out, relative from the module root", root: module, out: func(gitignoreDirs) string { return "mangosim-out" }, chdir: module, want: "*\n"},
		{name: "no module: the working directory is the root", root: func(gitignoreDirs) string { return "." }, out: own, chdir: module, want: "*\n"},
		{name: "the root, trailing slash", root: slashed(module), out: own, want: "*\n"},
		{name: "the root, unclean", root: func(d gitignoreDirs) string { return d.mod + pathSlash + "x" + pathSlash + ".." }, out: own, want: "*\n"},
		{name: "another directory as the root", root: func(d gitignoreDirs) string { return d.other }, out: own, want: ""},
		{name: "the root's parent as the root", root: func(d gitignoreDirs) string { return d.mod + pathSlash + ".." }, out: own, want: ""},
		{name: "the module root itself (-out .)", root: module, out: module, want: ""},
		{name: "the module root itself, trailing slash", root: module, out: slashed(module), want: ""},
		{name: "the module root itself with the user's .gitignore", root: module, out: module, before: "keep/\n", want: "keep/\n"},
		{name: "a directory under the module's mangosim-out", root: module, out: under("mangosim-out/exec"), want: ""},
		{name: "a prefix of the name: mangosim-ou", root: module, out: under("mangosim-ou"), want: ""},
		{name: "an extension of the name: mangosim-out-2", root: module, out: under("mangosim-out-2"), want: ""},
		{name: "another sibling: out", root: module, out: under("out"), want: ""},
		{name: "mangosim-out under another parent", root: module, out: far, want: ""},
		{name: "mangosim-out under another parent, with the user's .gitignore", root: module, out: far, before: "keep/\n", want: "keep/\n"},
		{name: "an empty Out", root: module, out: func(gitignoreDirs) string { return "" }, want: ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := gitignoreDirs{mod: filepath.Join(t.TempDir(), "module"), other: filepath.Join(t.TempDir(), "elsewhere")}
			if err := os.MkdirAll(d.mod, 0o755); err != nil {
				t.Fatal(err)
			}
			if c.chdir != nil {
				t.Chdir(c.chdir(d))
			}
			out, err := filepath.Abs(c.out(d))
			if err != nil {
				t.Fatal(err)
			}
			if c.before != "" {
				put(t, filepath.Join(out, ".gitignore"), c.before)
			}
			_, statErr := os.Lstat(out) // ErrNotExist: only the sweep could make out
			if err := sweepGitignore(c.out(d), c.root(d)); err != nil {
				t.Fatalf("sweepGitignore(%q, %q) = %v", c.out(d), c.root(d), err)
			}
			gi := filepath.Join(out, ".gitignore")
			b, err := os.ReadFile(gi)
			if c.want == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s after = %q, %v; want none", gi, b, err)
				}
				if errors.Is(statErr, os.ErrNotExist) {
					if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s was made; a directory the user named is left alone (err %v)", out, err)
					}
				}
				return
			}
			if err != nil || string(b) != c.want {
				t.Errorf("%s after = %q, %v; want %q", gi, b, err, c.want)
			}
		})
	}
}

// TestSweepWritesGitignore: after a sweep, the module's own mangosim-out holds
// a .gitignore of the single line "*" when it had none (so git status leaves
// the sweep alone) and keeps one that was there. An Out the user named gets
// none, the module root included (`mangosim test -out .`), whether it was
// there before or not, and keeps whatever .gitignore it held. The scenario's
// own directory gets none: the backend lists every file under it as a stored
// key. The first rows run sweep against a temporary module root, each in its
// own directories; the last four go through the entry points a user reaches,
// Sweep and Run, with this module's real mangosim-out and with a directory
// the user named.
func TestSweepWritesGitignore(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	s := kv(true)
	s.Name = "kv-gitignore"
	for _, c := range []struct {
		name   string
		out    string // Options.Out, relative to the row's temp dir
		exists bool   // Out is there before the sweep
		before string // the .gitignore it holds before the sweep ("" with exists: none)
		want   string // the .gitignore it holds after it ("" = none)
	}{
		{name: "the module's mangosim-out, missing", out: "module/mangosim-out", want: "*\n"},
		{name: "the module's mangosim-out without a .gitignore", out: "module/mangosim-out", exists: true, want: "*\n"},
		{name: "the module's mangosim-out with the user's .gitignore", out: "module/mangosim-out", exists: true, before: "keep/\n", want: "keep/\n"},
		{name: "the module root itself, with no .gitignore (-out .)", out: "module", exists: true, want: ""},
		{name: "a user-named Out that is missing", out: "elsewhere/mangosim-out", want: ""},
		{name: "a user-named Out named mangosim-out, without a .gitignore", out: "elsewhere/mangosim-out", exists: true, want: ""},
		{name: "a user-named Out with the user's .gitignore", out: "elsewhere/mangosim-out", exists: true, before: "keep/\n", want: "keep/\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			mod, out := filepath.Join(base, "module"), filepath.Join(base, c.out)
			if c.exists {
				if err := os.MkdirAll(out, 0o755); err != nil {
					t.Fatal(err)
				}
				if c.before != "" {
					put(t, filepath.Join(out, ".gitignore"), c.before)
				}
			}
			rep, err := sweep(s, Options{A: 1, B: 1, Jobs: 1, Out: out}, "", mod)
			if err != nil || rep == nil || rep.Runs != 1 || rep.Dir != filepath.Join(out, "kv-gitignore") {
				t.Fatalf("sweep = %+v, %v", rep, err)
			}
			checkSweepOutput(t, out, rep.Dir, c.want)
		})
	}

	// Through the entry points a user reaches, which hand sweep this module's
	// real root: Sweep (Options.Out) and Run (MANGOSIM_OUT; the test behind
	// `mangosim test` and plain go test). Each one twice: with the module's own
	// mangosim-out, which ends with a .gitignore, the user's file if one is
	// there, else "*" (a "*" left there by an earlier row or by another
	// package's sweep is removed first, so the row shows this entry point
	// writing it; should another package's sweep recreate it during the row,
	// as go test ./... can, the "written" half is the rows above); and with a
	// directory the user named, which ends with none (`mangosim test -out DIR`
	// is the last row: it sets MANGOSIM_OUT and runs go test).
	viaSweep := func(t *testing.T, out string) (string, error) {
		rep, err := Sweep(s, Options{A: 1, B: 1, Jobs: 1, Out: out})
		if err != nil || rep == nil {
			return "", err
		}
		return rep.Dir, nil
	}
	viaRun := func(t *testing.T, out string) (string, error) {
		t.Setenv("MANGOSIM_SEEDS", "1:1")
		t.Setenv("MANGOSIM_J", "1")
		t.Setenv("MANGOSIM_OUT", out) // "" is unset to EnvOptions: the module's own mangosim-out
		t.Setenv("MANGOSIM_REPLAY", "")
		Run(t, s)
		o, err := EnvOptions()
		if err != nil {
			return "", err
		}
		return filepath.Join(o.Out, s.Name), nil
	}
	for _, c := range []struct {
		name string
		user bool // Out is a directory the user named (a temporary one), not the module's own
		run  func(t *testing.T, out string) (scenarioDir string, err error)
	}{
		{name: "Sweep: the module's own mangosim-out", run: viaSweep},
		{name: "Sweep: an Out the user named", user: true, run: viaSweep},
		{name: "Run: the module's own mangosim-out", run: viaRun},
		{name: "Run: MANGOSIM_OUT names a directory", user: true, run: viaRun},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "mangosim-out")
			if !c.user {
				out = defaultOut(moduleRoot())
			}
			gi := filepath.Join(out, ".gitignore")
			before, err := os.ReadFile(gi)
			had := err == nil
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			want := ""
			if !c.user {
				want = "*\n"
				if had && string(before) != want {
					want = string(before) // the user's own file: kept
				} else if had {
					if err := os.Remove(gi); err != nil { // mangosim's own "*": the row must show it written again
						t.Fatal(err)
					}
				}
			}
			scenarioDir, err := c.run(t, out)
			if err != nil {
				t.Fatalf("sweep = %v", err)
			}
			checkSweepOutput(t, out, scenarioDir, want)
		})
	}
}

// checkSweepOutput is what every sweep of one seed leaves: its results in
// scenarioDir (shard.json says one run), no .gitignore inside scenarioDir,
// and wantGitignore ("" = none) in out, one level above.
func checkSweepOutput(t *testing.T, out, scenarioDir, wantGitignore string) {
	t.Helper()
	gi := filepath.Join(out, ".gitignore")
	if b, err := os.ReadFile(gi); wantGitignore == "" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after the sweep = %q, %v; want none", gi, b, err)
		}
	} else if err != nil || string(b) != wantGitignore {
		t.Errorf("%s after the sweep = %q, %v; want %q", gi, b, err, wantGitignore)
	}
	if _, err := os.Lstat(filepath.Join(scenarioDir, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the scenario's directory has a .gitignore of its own (err %v)", err)
	}
	if b, err := os.ReadFile(filepath.Join(scenarioDir, "shard.json")); err != nil || !bytes.Contains(b, []byte(`"runs": 1`)) {
		t.Errorf("shard.json of the sweep: %v, %s", err, b)
	}
}
