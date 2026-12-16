package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// outsideFill maps an initShapes name to the fill_test.go that fills that
// shape's blank through the matching crash kit example: the example's own
// ParseBug reads MANGOSIM_DEMO_BUG, as TestCrashKV in
// examples/crashkv/store_test.go and TestCrashLog in
// examples/crashlog/store_test.go do, which the adapt literals copy; the
// examples' chunk constants are unexported, so the sizes are literals.
var outsideFill = map[string]string{
	"kv": `package p
import (
	"os"
	"go.escoza.com/mangosim/examples/crashkv"
	"go.escoza.com/mangosim/mangosim/crashtest"
)

func fillOpen(dir string) (crashtest.KVStore, error) {
	bug, err := crashkv.ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		return crashtest.KVStore{}, err
	}
	s, err := crashkv.Open(dir, bug, 1<<20)
	if err != nil {
		return crashtest.KVStore{}, err
	}
	return crashtest.KVStore{Put: s.Put, Delete: s.Delete, Get: s.Get, Close: s.Close}, nil
}
`,
	"log": `package p
import (
	"os"
	"go.escoza.com/mangosim/examples/crashlog"
	"go.escoza.com/mangosim/mangosim/crashtest"
)

func fillOpen(dir string) (crashtest.LogStore, error) {
	bug, err := crashlog.ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		return crashtest.LogStore{}, err
	}
	s, err := crashlog.Open(dir, bug, 64<<10)
	if err != nil {
		return crashtest.LogStore{}, err
	}
	return crashtest.LogStore{Append: s.Append, Records: s.Records, Close: s.Close, Sync: s.Sync}, nil
}
`,
}

// outsideSplice fills the blank function of the crash_test.go at path the
// way a user would: it replaces only the blank's body with a call to the
// fill's fillOpen, and cuts the template's "errors" import line once no
// `errors.` selector is left. Byte splices only (no go/printer, which
// re-places the comments of the removed body).
func outsideSplice(t *testing.T, path, blank string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, b, 0)
	if err != nil {
		t.Fatalf("%s does not parse: %v", path, err)
	}
	var fn *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == blank {
			fn = fd
			break
		}
	}
	if fn == nil {
		t.Fatalf("%s defines no func %s to fill in", path, blank)
	}
	lo, hi := fset.Position(fn.Body.Lbrace).Offset, fset.Position(fn.Body.Rbrace).Offset+1
	out := string(b[:lo]) + "{\n\treturn fillOpen(dir)\n}" + string(b[hi:])
	if !strings.Contains(out, "errors.") {
		// The import block precedes every declaration: its positions hold in out.
		for _, imp := range f.Imports {
			if imp.Path.Value != `"errors"` {
				continue
			}
			lo, hi := fset.Position(imp.Pos()).Offset, fset.Position(imp.End()).Offset+1
			for lo > 0 && out[lo-1] != '\n' {
				lo--
			}
			for hi < len(out) && out[hi-1] != '\n' {
				hi++
			}
			out = out[:lo] + out[hi:]
			break
		}
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

// outsideModule builds the user side of the run in a temp module outside the
// repo: the require and replace of checkCrashExample pointed at root (the
// checkout), the checkout's go.sum, a p package, and the shape's crash_test.go,
// written by `mangosim init crash` as a process. Fails unless init exits 0 and
// stdout names the file it wrote.
func outsideModule(t *testing.T, root, bin, shape string) string {
	t.Helper()
	mod := initTempDir(t)
	sum, err := os.ReadFile(filepath.Join(moduleRoot(), "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod": "module ex\n\ngo 1.26.0\n\nrequire go.escoza.com/mangosim v0.0.0\n\nreplace go.escoza.com/mangosim => " + root + "\n",
		"go.sum": string(sum),
		"p/p.go": "package p\n",
	} {
		if err := os.MkdirAll(filepath.Join(mod, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mod, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var so, se strings.Builder
	cmd := exec.Command(bin, "init", "crash", "-shape", shape, "-dir", "./p")
	cmd.Dir, cmd.Stdout, cmd.Stderr = mod, &so, &se
	if err := cmd.Run(); err != nil || !strings.Contains(so.String(), "p/crash_test.go") {
		t.Fatalf("mangosim init crash -shape %s -dir ./p: %v, want exit 0 and p/crash_test.go on stdout\nstdout:\n%s\nstderr:\n%s", shape, err, so.String(), se.String())
	}
	return mod
}

// outsideEnv is the environment a user's shell has: the caller's with every
// MANGOSIM_* removed (checkOffline), the mangosim just built first on PATH,
// no go.work, and the caller's GOFLAGS with -mod=mod last (crashBuildGOFLAGS).
// Keys are rebuilt from a map, so a caller PATH or GOFLAGS is replaced in
// place: the child never sees one key twice.
func outsideEnv(binDir string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "MANGOSIM_") || k == "GOWORK" {
			continue
		}
		env[k] = v
	}
	env["PATH"] = binDir + ":" + env["PATH"]
	env["GOFLAGS"] = crashBuildGOFLAGS(os.Getenv("GOFLAGS"))
	env["GOWORK"] = "off"
	var out []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// outsideRun runs one of the user's literal commands as a shell in mod and
// returns its exit code and combined output (a command that did not run,
// bash itself failing, fails the test).
func outsideRun(t *testing.T, mod, binDir, script string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir, cmd.Env = mod, outsideEnv(binDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("bash -c %q: %v\n%s", script, err, out)
		}
		return ee.ExitCode(), string(out)
	}
	return 0, string(out)
}

// outsideReport reads and unmarshals the report exec wrote at path.
func outsideReport(t *testing.T, path, out string) *execReport {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v\n%s", path, err, out)
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return &rep
}

// emptyTable is the problem a table with no rows is: a check that loops over
// it runs nothing and passes, so the caller must refuse, not go on.
func emptyTable(name string, n int) string {
	if n > 0 {
		return ""
	}
	return name + " is empty: no row ran"
}

// outsideShapeProblems is outsideShapes' check, pure: every way fill and
// shapes drift, in this order, the empty-table line, then every fill key
// (sorted) with no shape of that name, then every shape with no fill row. It
// looks names up in its shapes argument, not in the global table, so tests
// pass their own rows.
func outsideShapeProblems(fill map[string]string, shapes []initShape) []string {
	var p []string
	if m := emptyTable("initShapes", len(shapes)); m != "" {
		p = append(p, m)
	}
	for _, name := range slices.Sorted(maps.Keys(fill)) {
		found := false
		for _, s := range shapes {
			if s.name == name {
				found = true
				break
			}
		}
		if !found {
			p = append(p, "outsideFill row "+name+": no initShapes row of that name")
		}
	}
	for _, sh := range shapes {
		if fill[sh.name] == "" {
			p = append(p, "initShapes row "+sh.name+": no outsideFill row, so the shape cannot be filled")
		}
	}
	return p
}

// outsideShapes checks outsideFill against initShapes both ways: neither
// table empty (an empty table would check nothing and pass), every
// outsideFill row naming a shape, and every shape having a fill row.
// TestInitCrashOutsideShapes runs it under -short, and
// TestInitCrashOutsideModule calls it too, so the two cannot drift.
func outsideShapes(t *testing.T) {
	t.Helper()
	if p := outsideShapeProblems(outsideFill, initShapes); len(p) > 0 {
		t.Fatalf("%s", strings.Join(p, "\n"))
	}
}

// TestInitCrashOutsideShapes is the table check alone: no build and no
// subprocess, so the unit gate's -short run catches a new initShapes row
// with no outsideFill row. The rows below pin outsideShapeProblems and
// emptyTable themselves: an emptied table must fail here, not pass.
func TestInitCrashOutsideShapes(t *testing.T) {
	outsideShapes(t)
	for _, tt := range []struct {
		name   string
		fill   map[string]string
		shapes []initShape
		want   []string
	}{
		{"both tables empty", map[string]string{}, nil,
			[]string{"initShapes is empty: no row ran"}},
		{"shapes empty, fill x", map[string]string{"x": "f"}, nil,
			[]string{"initShapes is empty: no row ran", "outsideFill row x: no initShapes row of that name"}},
		{"fill x with no shape", map[string]string{"a": "f", "x": "f"}, []initShape{{name: "a"}},
			[]string{"outsideFill row x: no initShapes row of that name"}},
		{"shape b with no fill", map[string]string{"a": "f"}, []initShape{{name: "a"}, {name: "b"}},
			[]string{"initShapes row b: no outsideFill row, so the shape cannot be filled"}},
		{"shapes a and b, both filled", map[string]string{"a": "f", "b": "f"}, []initShape{{name: "a"}, {name: "b"}},
			nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := outsideShapeProblems(tt.fill, tt.shapes); !slices.Equal(got, tt.want) {
				t.Fatalf("outsideShapeProblems(%s) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
	if got := emptyTable("t", 0); got != "t is empty: no row ran" {
		t.Fatalf(`emptyTable("t", 0) = %q, want "t is empty: no row ran"`, got)
	}
	if got := emptyTable("t", 1); got != "" {
		t.Fatalf(`emptyTable("t", 1) = %q, want ""`, got)
	}
}

// TestInitCrashOutsideModule is the crash kit's end-to-end proof from an
// outside install (crash-kit plan section 6 K7): per shape, init crash as a
// process in an outside module, the blank filled, then the user's commands.
func TestInitCrashOutsideModule(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim and runs go test -exec in a module outside the repo")
	}
	outsideShapes(t)
	root, binDir := moduleRoot(), initTempDir(t)
	bin := filepath.Join(binDir, "mangosim")
	cmd := exec.Command("go", "build", "-o", bin, "go.escoza.com/mangosim/cmd/mangosim")
	cmd.Dir, cmd.Env = root, outsideEnv(binDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build go.escoza.com/mangosim/cmd/mangosim: %v\n%s", err, out)
	}
	for _, s := range initShapes {
		t.Run(s.name, func(t *testing.T) {
			mod := outsideModule(t, root, bin, s.name)
			outsideSplice(t, filepath.Join(mod, "p", "crash_test.go"), s.blank)
			if err := os.WriteFile(filepath.Join(mod, "p", "fill_test.go"), []byte(outsideFill[s.name]), 0o644); err != nil {
				t.Fatal(err)
			}
			if rc, out := outsideRun(t, mod, binDir, "go test -race -count=1 -run '^"+s.testFunc+"$' ./p"); rc != 0 {
				t.Fatalf("native race run: exit %d, want 0\n%s", rc, out)
			}
			seed := `MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^` + s.testFunc + `$' ./p`
			script := `eval "$(mangosim env)" && ` + seed
			rc, out := outsideRun(t, mod, binDir, script)
			if rc != 0 {
				t.Fatalf("seeds 1:50 under mangosim exec: exit %d, want 0\n%s", rc, out)
			}
			// A stable pass prints no summary line (exec reports a test only
			// when verbose or not stable-pass), so the summary is the record
			// exec wrote, at execOutDir's default out dir.
			_, pkg, _ := execPackage(filepath.Join(mod, "p"))
			rep := outsideReport(t, filepath.Join(mod, "mangosim-out", "exec", filepath.FromSlash(pkg), "report.json"), out)
			if tt := testByName(rep, s.testFunc); tt == nil || tt.Rollup != rollStablePass || len(tt.Seeds) != 50 {
				t.Fatalf("seeds 1:50 under mangosim exec: rollup %+v, want %s over 50 seeds\n%s", tt, rollStablePass, out)
			}
			if rc, out := outsideRun(t, mod, binDir, `eval "$(mangosim env)" && MANGOSIM_DEMO_BUG=nosync `+seed); rc != 1 {
				t.Fatalf("seeds 1:50 under mangosim exec with MANGOSIM_DEMO_BUG=nosync: exit %d, want exactly 1\n%s", rc, out)
			} else {
				// The nosync run overwrote the report, and exec prints only
				// one seed: every failing seed's trace must name only the
				// nosync rule, not just the seed exec printed.
				rep := outsideReport(t, filepath.Join(mod, "mangosim-out", "exec", filepath.FromSlash(pkg), "report.json"), out)
				tt := testByName(rep, s.testFunc)
				if tt == nil || tt.Rollup != rollFaultFail {
					t.Fatalf("nosync run: rollup %+v, want %s\n%s", tt, rollFaultFail, out)
				}
				if p := killRuleProblems(tt, []string{crashtest.RuleAckedSurvives}, false); len(p) > 0 {
					t.Fatalf("nosync run: not every failing seed's trace names only %q:\n%s\nmangosim exec printed:\n%s", crashtest.RuleAckedSurvives, strings.Join(p, "\n"), out)
				}
			}
		})
	}
}
