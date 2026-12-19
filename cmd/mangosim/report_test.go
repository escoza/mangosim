package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/viewer"
)

// reportFix is one failing mangosim exec run of the classify fixture's TestFail
// (seed 1), built with -trimpath and recorded with $ZONEINFO set, so its
// header holds all three host paths. Built once per test binary (the report
// tests run at -count=20); removeReportFixture deletes it from TestMain.
var reportFix struct {
	once  sync.Once
	dir   string // the temporary directory holding the binary and the recording
	trace string // the recorded trace.txt
	zone  string // the $ZONEINFO of the recording
	err   error
}

func removeReportFixture() {
	if reportFix.dir != "" {
		os.RemoveAll(reportFix.dir)
	}
}

// reportFixture returns the recorded trace of reportFix.
func reportFixture(t *testing.T) string {
	t.Helper()
	reportFix.once.Do(func() {
		reportFix.err = recordReportFixture(t)
	})
	if reportFix.err != nil {
		t.Fatal(reportFix.err)
	}
	return reportFix.trace
}

func recordReportFixture(t *testing.T) error {
	d, err := os.MkdirTemp("", "mangosim-report-fixture-")
	if err != nil {
		return err
	}
	reportFix.dir = d
	goroot, err := goenv.GOROOT()
	if err != nil {
		return err
	}
	reportFix.zone = filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	wasm := filepath.Join(d, "classify.test.wasm")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", wasm, ".")
	cmd.Dir = filepath.Join(testWd, classifyDir)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go test -c -trimpath: %v\n%s", err, b)
	}
	reportFix.trace, err = recordClassify(t, wasm, filepath.Join(testWd, classifyDir), filepath.Join(d, "out"))
	return err
}

// recordClassify records reportFix's run (TestFail, seed 1, $ZONEINFO set)
// of wasm from the package directory dir into out and returns the trace,
// whose recorded package directory is dir.
func recordClassify(t *testing.T, wasm, dir, out string) (string, error) {
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out, "ZONEINFO": reportFix.zone}
	t.Chdir(dir)
	var so, se bytes.Buffer
	rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestFail$"}, func(k string) string { return env[k] }, &so, &se)
	if rc != 1 {
		return "", fmt.Errorf("recording: mangosim exec exited %d, want 1\n%s%s", rc, so.String(), se.String())
	}
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	if err != nil {
		return "", err
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return "", err
	}
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		return "", fmt.Errorf("recording: report %+v has no trace", rep.Tests)
	}
	return rep.Tests[0].Seeds[0].Trace, nil
}

// readTrace parses the trace file at p.
func readTrace(t *testing.T, p string) (host.Header, []byte) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(b, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return h, body
}

// writeTraceFile writes h and body as a trace file in a new temporary directory.
func writeTraceFile(t *testing.T, h host.Header, body []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(p, h.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	testCommit = "0123456789abcdef0123456789abcdef01234567"
	otherSHA   = "ffffffffffffffffffffffffffffffffffffffff"
	testRepo   = "https://example.com/proj.git"
)

// fakeGit answers report's git calls for the package directory pkgDir (each
// other directory gets another commit and no remote), recording each call.
type fakeGit struct {
	pkgDir, commit, repo, status string
	fail                         bool
	calls                        [][]string
}

func (g *fakeGit) run(args ...string) (string, error) {
	g.calls = append(g.calls, args)
	if g.fail {
		return "fatal: not a git repository", fmt.Errorf("exit status 128")
	}
	if len(args) < 2 || args[0] != "-C" || args[1] != g.pkgDir {
		if len(args) >= 3 && args[2] == "rev-parse" {
			return otherSHA + "\n", nil
		}
		return "", fmt.Errorf("exit status 2")
	}
	switch strings.Join(args[2:], " ") {
	case "rev-parse HEAD":
		return g.commit + "\n", nil
	case "remote get-url origin":
		return g.repo + "\n", nil
	case "status --porcelain -- .":
		return g.status, nil
	}
	return "", fmt.Errorf("unexpected git call %q", args)
}

// failCheck is a bundle check that reports a reproduced plain failure.
func failCheck(string, io.Writer, io.Writer) (int, outcome) {
	return 1, outcome{Class: clsFail, Out: newGuestOut([]string{"--- FAIL: TestFail", "deliberate failure"})}
}

// reportEnv is one report run's setup: the fake git and the injected deps.
type reportEnv struct {
	git  *fakeGit
	deps reportDeps
}

func newReportEnv(t *testing.T, trace string, check func(string, io.Writer, io.Writer) (int, outcome)) *reportEnv {
	t.Helper()
	h, _ := readTrace(t, trace)
	g := &fakeGit{pkgDir: h.Exec["dir"], commit: testCommit, repo: testRepo}
	return &reportEnv{git: g, deps: reportDeps{
		git: g.run,
		tool: func() viewer.ReportTool {
			return viewer.ReportTool{ModuleVersion: "v0.1.0", OS: "linux", Arch: "amd64"}
		},
		check: check,
	}}
}

// run runs report from the fixture's package directory (where a replay
// finds the package) and returns its exit code, stdout and stderr.
func (e *reportEnv) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return e.runIn(t, filepath.Join(testWd, classifyDir), args...)
}

// runIn is run from the directory dir: report replays the trace (or the
// bundle's own scrubbed trace.txt) from there, so dir decides which checkout
// the mount is resolved from.
func (e *reportEnv) runIn(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	t.Chdir(dir)
	var so, se bytes.Buffer
	rc := reportRun(args, e.deps, &so, &se)
	return rc, so.String(), se.String()
}

// readDoc reads and decodes the bundle document in dir.
func readDoc(t *testing.T, dir string) *viewer.Report {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, bundleName(roleDoc)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	doc, err := viewer.DecodeReport(f)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// leftovers lists what is in parent besides keep: a bundle or a temporary
// sibling left by a run that should have left nothing.
func leftovers(t *testing.T, parent string, keep ...string) []string {
	t.Helper()
	ents, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if !contains(keep, e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// TestReportDocGolden is RR1's check: the document report writes for the
// fixture run, through the real bundle check (a real replay), equals the
// golden, and every field this run can set is set (not install_version: the
// test binary names itself by a digest, no release, so the document has the
// build line; TestReportToolFields covers it). Masked: the guest's
// sha256 (a comment edit of the fixture moves it), the host revision (a hash
// of the test binary), the time zone database's sha256 and size (GOROOT's),
// and the sha256 of the files that hold them.
func TestReportDocGolden(t *testing.T) {
	trace := reportFixture(t)
	e := newReportEnv(t, trace, reproduceBundle)
	out := filepath.Join(t.TempDir(), "bundle")
	rc, so, se := e.run(t, "-o", out, trace)
	if rc != 0 {
		t.Fatalf("report exited %d\n%s%s", rc, so, se)
	}
	doc := readDoc(t, out)
	for name, v := range map[string]string{
		"format": doc.Format, "kind": doc.Kind, "repo": doc.Repo, "commit": doc.Commit, "pkg": doc.Pkg, "test": doc.Test,
		"class": doc.Class, "output.head": doc.Output.Head, "tool.host": doc.Tool.Host, "tool.module_version": doc.Tool.ModuleVersion,
		"tool.go": doc.Tool.Go, "tool.os": doc.Tool.OS, "tool.arch": doc.Tool.Arch,
		"hashes.guest": doc.Hashes.Guest, "hashes.mount": doc.Hashes.Mount, "hashes.trace": doc.Hashes.Trace,
	} {
		if v == "" {
			t.Errorf("run.json %s is empty", name)
		}
	}
	if doc.Seed != 1 || len(doc.Args) == 0 || len(doc.Exec) == 0 || len(doc.Env) == 0 || len(doc.Files) != 3 || doc.Trace.Bytes == 0 {
		t.Errorf("run.json lists not all set: seed %d, %d args, %d exec, %d env, %d files, trace %+v", doc.Seed, len(doc.Args), len(doc.Exec), len(doc.Env), len(doc.Files), doc.Trace)
	}
	zb, err := os.ReadFile(reportFix.zone)
	if err != nil {
		t.Fatal(err)
	}
	zs := sha256.Sum256(zb)
	for i := range doc.Files {
		if doc.Files[i].Name != bundleName(roleDoc) {
			doc.Files[i].SHA256, doc.Files[i].Size = "$SHA256", 0
		}
	}
	raw, err := encodeDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	mask := []string{doc.Hashes.Guest, "$EXEC_GUEST", host.HostVersion(), "$HOSTREV", hex.EncodeToString(zs[:]), "$ZONEINFO_SHA256"}
	if doc.Hashes.Mount != "" {
		// hashes.mount covers the module root around the fixture (this
		// checkout's whole module for a package of it), so it moves with
		// every checkout edit; the fixture-local pin is
		// TestExecModuleMountHash.
		mask = append(mask, doc.Hashes.Mount, "$MOUNT_SHA256")
	}
	got := strings.NewReplacer(mask...).Replace(string(raw))
	golden := filepath.Join(testWd, "testdata", "report", "run.json.golden")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (record it with -run '^TestReportDocGolden$' -update)", err)
	}
	if got != string(want) {
		t.Errorf("run.json differs from %s (masked: guest sha256, host revision, zoneinfo sha256, file sha256 and sizes)\ngot:\n%s\nwant:\n%s", golden, got, want)
	}
}

// TestReportKinds is the report kinds table (A2, A3): every target form
// replayFileRelax dispatches on (a strings.HasPrefix on want.Target in
// replay.go) has a row, only exec:<test> is supported, and a target of no
// row is refused naming it.
func TestReportKinds(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(testWd, "replay.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var forms []string
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) != 2 {
			return true
		}
		if sel, ok := c.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "HasPrefix" {
			return true
		}
		if x, ok := c.Args[0].(*ast.SelectorExpr); !ok || x.Sel.Name != "Target" {
			return true
		}
		if lit, ok := c.Args[1].(*ast.BasicLit); ok {
			s, _ := strconv.Unquote(lit.Value)
			forms = append(forms, s)
		}
		return true
	})
	if len(forms) < 2 {
		t.Fatalf("replay.go dispatches on %q; want at least exec: and sim: (has the dispatch moved?)", forms)
	}
	for _, p := range forms {
		found := false
		for _, k := range reportKinds {
			found = found || k.prefix == p
		}
		if !found {
			t.Errorf("replay.go dispatches on target prefix %q; reportKinds has no row for it", p)
		}
	}
	supported := 0
	for _, k := range reportKinds {
		if k.refuse == "" {
			supported++
		}
	}
	if supported != 1 {
		t.Errorf("reportKinds supports %d forms, want exactly one (exec:)", supported)
	}
	for _, c := range []struct{ target, want string }{
		{"exec:TestA", ""},
		{"sim:TestB", "this is a sim.Run trace (replay it with the go test command in its header)"},
		{"raft", `target "raft" is not one`},
		{"", `target "" is not one`},
		{"exe:TestA", `target "exe:TestA" is not one`},
	} {
		err := reportKindErr(c.target)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("target %q refused: %v", c.target, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("target %q: got %v, want it to contain %q", c.target, err, c.want)
		}
	}
}

// TestReportRefusals: each refusal is decided before anything is written:
// exit 2, the message, the check never runs, and no bundle, temporary
// sibling or change of an existing -o.
func TestReportRefusals(t *testing.T) {
	trace := reportFixture(t)
	h, body := readTrace(t, trace)
	retarget := h
	retarget.Target = "sim:TestFail"
	noGuest := h
	noGuest.Exec = map[string]string{}
	for k, v := range h.Exec {
		if k != "guest_dir" {
			noGuest.Exec[k] = v
		}
	}
	cases := []struct {
		name  string
		trace string
		args  []string
		nogit bool
		full  bool   // -o exists and holds a file
		nodir bool   // -o's parent does not exist
		want  string // in stderr
	}{
		{"not an exec trace", writeTraceFile(t, retarget, body), nil, false, false, false, "this is a sim.Run trace"},
		{"no guest_dir", writeTraceFile(t, noGuest, body), nil, false, false, false, "was built without -trimpath, so it replays only on this machine"},
		{"non-empty -o", trace, nil, false, true, false, "exists and is not empty"},
		{"no git and no -repo", trace, nil, true, false, false, "is not a git checkout"},
		{"no git, -commit but no -repo", trace, []string{"-commit", testCommit}, true, false, false, "has no git remote origin"},
		{"-commit not 40-hex", trace, []string{"-commit", "abc123"}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit 41 hex", trace, []string{"-commit", testCommit + "a"}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit 39 hex", trace, []string{"-commit", testCommit[1:]}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit upper-case hex", trace, []string{"-commit", strings.ToUpper(testCommit)}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit trailing newline", trace, []string{"-commit", testCommit + "\n"}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit trailing space", trace, []string{"-commit", testCommit + " "}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit leading space", trace, []string{"-commit", " " + testCommit}, false, false, false, "is not a 40-hex git commit id"},
		{"-commit 40 hex after a prefix", trace, []string{"-commit", "x" + testCommit}, false, false, false, "is not a 40-hex git commit id"},
		{"-o .", trace, []string{"-o", "."}, false, false, false, "names no new directory"},
		{"-o /", trace, []string{"-o", "/"}, false, false, false, "names no new directory"},
		{"-o ..", trace, []string{"-o", ".."}, false, false, false, "names no new directory"},
		{"-o's parent missing", trace, nil, false, false, true, "does not exist"},
		{"no trace", "", nil, false, false, false, "usage: mangosim report"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checks := 0
			e := newReportEnv(t, trace, func(string, io.Writer, io.Writer) (int, outcome) { checks++; return 1, outcome{Class: clsFail} })
			e.git.fail = c.nogit
			parent := t.TempDir()
			out := filepath.Join(parent, "bundle")
			if c.nodir {
				out = filepath.Join(parent, "missing", "bundle")
			}
			if c.full {
				if err := os.Mkdir(out, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(out, "keep"), []byte("mine"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			args := append([]string{"-o", out}, c.args...)
			if c.trace != "" {
				args = append(args, c.trace)
			}
			rc, _, se := e.run(t, args...)
			if rc != 2 || !strings.Contains(se, c.want) {
				t.Errorf("exit %d, stderr %q; want exit 2 and %q", rc, se, c.want)
			}
			if checks != 0 {
				t.Errorf("the bundle check ran %d times", checks)
			}
			keep := []string{}
			if c.full {
				keep = append(keep, "bundle")
				if b, err := os.ReadFile(filepath.Join(out, "keep")); err != nil || string(b) != "mine" {
					t.Errorf("-o's file is now %q, %v", b, err)
				}
				if l := leftovers(t, out, "keep"); len(l) != 0 {
					t.Errorf("report wrote %q into the existing -o", l)
				}
			}
			if l := leftovers(t, parent, keep...); len(l) != 0 {
				t.Errorf("left %q", l)
			}
		})
	}
}

// TestReportOutPath: -o with trailing slashes is the same directory as
// without them, for a missing -o and for an existing empty one (the bundle
// is written there and nothing else is left in the parent); a refusal of -o
// (a regular file, a missing parent) comes before the check runs.
func TestReportOutPath(t *testing.T) {
	trace := reportFixture(t)
	for _, c := range []struct {
		name   string
		suffix string // appended to <parent>/bundle
		mkdir  bool   // -o exists, empty
		file   bool   // -o is a regular file
		nodir  bool   // -o's parent does not exist
		want   string // "" = writes the bundle; else in stderr, exit 2
	}{
		{"missing", "", false, false, false, ""},
		{"missing, trailing slash", "/", false, false, false, ""},
		{"missing, two trailing slashes", "//", false, false, false, ""},
		{"empty", "", true, false, false, ""},
		{"empty, trailing slash", "/", true, false, false, ""},
		{"a regular file", "", false, true, false, "not a directory"},
		{"a regular file, trailing slash", "/", false, true, false, "not a directory"},
		{"missing parent, trailing slash", "/", false, false, true, "/missing/bundle does not exist"},
	} {
		t.Run(c.name, func(t *testing.T) {
			checks := 0
			e := newReportEnv(t, trace, func(d string, so, se io.Writer) (int, outcome) { checks++; return failCheck(d, so, se) })
			parent := t.TempDir()
			dir := filepath.Join(parent, "bundle")
			if c.nodir {
				dir = filepath.Join(parent, "missing", "bundle")
			}
			if c.mkdir {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if c.file {
				if err := os.WriteFile(dir, []byte("mine"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			rc, so, se := e.run(t, "-o", dir+c.suffix, trace)
			if c.want != "" {
				if rc != 2 || !strings.Contains(se, c.want) || checks != 0 {
					t.Errorf("exit %d, %d checks, stderr %q; want exit 2, no check and %q", rc, checks, se, c.want)
				}
				keep := []string{}
				if c.file {
					keep = append(keep, "bundle")
					if b, err := os.ReadFile(dir); err != nil || string(b) != "mine" {
						t.Errorf("-o's file is now %q, %v", b, err)
					}
				}
				if l := leftovers(t, parent, keep...); len(l) != 0 {
					t.Errorf("left %q", l)
				}
				return
			}
			if rc != 0 || checks != 1 || !strings.HasPrefix(so, "wrote "+dir+" (") {
				t.Fatalf("exit %d, %d checks, stdout %q, stderr %q; want 0, one check and wrote %s", rc, checks, so, se, dir)
			}
			if readDoc(t, dir).Class != clsFail {
				t.Errorf("the bundle in %s is not the run's", dir)
			}
			if l := leftovers(t, parent, "bundle"); len(l) != 0 {
				t.Errorf("left %q beside the bundle", l)
			}
		})
	}
	t.Run("empty, gains a file during the check", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "bundle")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		e := newReportEnv(t, trace, func(d string, so, se io.Writer) (int, outcome) {
			if err := os.WriteFile(filepath.Join(dir, "mine"), []byte("mine"), 0o644); err != nil {
				t.Fatal(err)
			}
			return failCheck(d, so, se)
		})
		rc, _, se := e.run(t, "-o", dir+"/", trace)
		if b, err := os.ReadFile(filepath.Join(dir, "mine")); rc != 2 || err != nil || string(b) != "mine" {
			t.Errorf("exit %d (%s), the file is %q, %v; want 2 and the file kept", rc, se, b, err)
		}
		if l := leftovers(t, parent, "bundle"); len(l) != 0 {
			t.Errorf("left %q", l)
		}
	})
}

// TestReportOnlyForReproducedFailure: a bundle exists only for a reproduced
// failing class, and exit 0 only with a bundle. One row per class (the
// check's exit code is replay's for it; a pass now exits 3, every other code
// is passed through), one per class whose replay code is not 1 with a check
// that still says 1 (the class guard: exit 2), and one for a trace whose body
// was edited (the real check: the replay differs); a row that writes no
// bundle leaves neither -o nor a temporary sibling.
func TestReportOnlyForReproducedFailure(t *testing.T) {
	trace := reportFixture(t)
	for _, cls := range append(append([]string{}, execClasses...), "unknown") {
		t.Run(cls, func(t *testing.T) {
			rcWant, _ := replayExecExit(cls)
			e := newReportEnv(t, trace, func(string, io.Writer, io.Writer) (int, outcome) {
				return rcWant, outcome{Class: cls}
			})
			parent := t.TempDir()
			out := filepath.Join(parent, "bundle")
			rc, so, se := e.run(t, "-o", out, trace)
			if rcWant == 1 {
				if rc != 0 || readDoc(t, out).Class != cls {
					t.Errorf("class %s: exit %d, want 0 and a bundle\n%s%s", cls, rc, so, se)
				}
				return
			}
			want := rcWant
			if rcWant == 0 {
				want = 3
				if !strings.Contains(se, "passes now; no report written") {
					t.Errorf("class %s: stderr %q, want the passes-now line", cls, se)
				}
			}
			if rc != want {
				t.Errorf("class %s: exit %d, want %d (check exit %d)", cls, rc, want, rcWant)
			}
			if l := leftovers(t, parent); len(l) != 0 {
				t.Errorf("class %s: left %q", cls, l)
			}
		})
	}
	for _, cls := range append(append([]string{}, execClasses...), "unknown") {
		if r, _ := replayExecExit(cls); r == 1 {
			continue
		}
		t.Run("check says 1 for "+cls, func(t *testing.T) {
			e := newReportEnv(t, trace, func(string, io.Writer, io.Writer) (int, outcome) { return 1, outcome{Class: cls} })
			parent := t.TempDir()
			rc, _, se := e.run(t, "-o", filepath.Join(parent, "bundle"), trace)
			if rc != 2 || !strings.Contains(se, "not a failing class") || len(leftovers(t, parent)) != 0 {
				t.Errorf("exit %d (%s), left %q; want 2, not a failing class, and nothing", rc, se, leftovers(t, parent))
			}
		})
	}
	t.Run("trace differs", func(t *testing.T) {
		h, body := readTrace(t, trace)
		i := bytes.Index(body, []byte("deliberate failure"))
		if i < 0 {
			t.Fatalf("the recorded body has no %q", "deliberate failure")
		}
		edited := bytes.Replace(body, []byte("deliberate failure"), []byte("deliberate fAilure"), 1)
		e := newReportEnv(t, trace, reproduceBundle)
		parent := t.TempDir()
		rc, so, _ := e.run(t, "-o", filepath.Join(parent, "bundle"), writeTraceFile(t, h, edited))
		if rc != 3 || !strings.Contains(so, "trace differs") {
			t.Errorf("exit %d, stdout %q; want 3 and trace differs", rc, so)
		}
		if l := leftovers(t, parent); len(l) != 0 {
			t.Errorf("left %q", l)
		}
	})
}

// TestReportChecksWrittenBundle: the check runs once, on a directory that is
// neither -o nor the recording's and holds the bundle's files; its exit code
// decides; and with the real check, a test.wasm damaged between the write
// and the check is refused.
func TestReportChecksWrittenBundle(t *testing.T) {
	trace := reportFixture(t)
	h, _ := readTrace(t, trace)
	for _, want := range []int{0, 1, 2, 3} {
		t.Run(strconv.Itoa(want), func(t *testing.T) {
			var dirs []string
			e := newReportEnv(t, trace, func(dir string, _, _ io.Writer) (int, outcome) {
				dirs = append(dirs, dir)
				for _, f := range bundleFiles {
					if _, err := os.Stat(filepath.Join(dir, f.name)); err != nil && bundleHas(f.role, h) {
						t.Errorf("the checked directory has no %s: %v", f.name, err)
					}
				}
				if _, err := loadBundle(dir, host.TraceForView); err != nil {
					t.Errorf("the checked directory is not a whole bundle: %v", err)
				}
				return want, outcome{Class: clsFail}
			})
			parent := t.TempDir()
			out := filepath.Join(parent, "bundle")
			rc, _, _ := e.run(t, "-o", out, trace)
			if len(dirs) != 1 {
				t.Fatalf("the check ran %d times, want once", len(dirs))
			}
			if dirs[0] == out || filepath.Dir(dirs[0]) == filepath.Dir(trace) || dirs[0] == filepath.Dir(trace) {
				t.Errorf("the check ran on %s (-o %s, recording %s)", dirs[0], out, trace)
			}
			wantRC := map[int]int{0: 3, 1: 0, 2: 2, 3: 3}[want]
			switch {
			case rc != wantRC:
				t.Errorf("check exit %d: report exited %d, want %d", want, rc, wantRC)
			case want != 1 && len(leftovers(t, parent)) != 0:
				t.Errorf("check exit %d: left %q", want, leftovers(t, parent))
			}
		})
	}
	t.Run("wasm damaged before the real check", func(t *testing.T) {
		e := newReportEnv(t, trace, func(dir string, so, se io.Writer) (int, outcome) {
			p := filepath.Join(dir, bundleName(roleWasm))
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, append(b, 0), 0o644); err != nil {
				t.Fatal(err)
			}
			return reproduceBundle(dir, so, se)
		})
		parent := t.TempDir()
		rc, _, se := e.run(t, "-o", filepath.Join(parent, "bundle"), trace)
		if rc != 2 || !strings.Contains(se, "bundle file test.wasm is damaged or was edited") {
			t.Errorf("exit %d, stderr %q; want 2 naming test.wasm", rc, se)
		}
		if l := leftovers(t, parent); len(l) != 0 {
			t.Errorf("left %q", l)
		}
	})
}

// TestReportErrorFromReproduction: class and reason come from the
// reproduction, not from mangosim exec's report.json beside the trace.
func TestReportErrorFromReproduction(t *testing.T) {
	trace := reportFixture(t)
	// Copy the recording's output tree, report.json two levels above the trace.
	src := filepath.Dir(filepath.Dir(filepath.Dir(trace)))
	dst := t.TempDir()
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	rel, _ := filepath.Rel(src, trace)
	tr := filepath.Join(dst, rel)
	rj := filepath.Join(dst, "report.json")
	b, err := os.ReadFile(rj)
	if err != nil {
		t.Fatal(err)
	}
	var rep map[string]any
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	seed := rep["tests"].([]any)[0].(map[string]any)["seeds"].([]any)[0].(map[string]any)
	seed["class"], seed["reason"] = clsTimeout, "an edited reason"
	if b, err = json.Marshal(rep); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rj, b, 0o644); err != nil {
		t.Fatal(err)
	}
	e := newReportEnv(t, trace, reproduceBundle)
	out := filepath.Join(t.TempDir(), "bundle")
	if rc, so, se := e.run(t, "-o", out, tr); rc != 0 {
		t.Fatalf("report exited %d\n%s%s", rc, so, se)
	}
	doc := readDoc(t, out)
	if doc.Class != clsFail || doc.Reason != "" || !strings.Contains(doc.Output.Head, "deliberate failure") {
		t.Errorf("run.json class %q reason %q output %q; want the reproduction's fail, no reason, the failure line", doc.Class, doc.Reason, doc.Output.Head)
	}
}

// TestReportToolFields: install_version is the recorded host when that is a
// release (host.HostVersion's name for a `go install @tag` or a release
// build), whatever the module version; module_version is copied as it is.
// The rows are the build shapes: `go install @tag` (host and module the
// tag), a release build (BuildRev the tag, module (devel)), a checkout
// build named by its revision (module a release when HEAD is tagged, a
// +dirty or a pseudo-version), a `go install @commit` (a pseudo-version)
// and a digest.
func TestReportToolFields(t *testing.T) {
	b, err := os.ReadFile(reportFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	const sha = "4481b24e88092db771014d4d2d68ba5c9b9b67e9"
	pseudo := "v0.0.0-20261124120000-0123456789ab"
	for _, c := range []struct{ host, mod, install string }{
		{"v1.2.3", "v1.2.3", "v1.2.3"},
		{"v0.1.0-rc.1", "v0.1.0-rc.1", "v0.1.0-rc.1"},
		{"v1.2.3", "(devel)", "v1.2.3"},
		{"v1.2.3", "", "v1.2.3"},
		{sha, "v1.2.3", ""},
		{sha + "+dirty", "v1.2.3+dirty", ""},
		{sha, pseudo, ""},
		{pseudo, pseudo, ""},
		{"exe:0123456789ab", "(devel)", ""},
		{"exe:0123456789ab", "v1.2.3", ""},
		{"exe:0123456789ab", "", ""},
	} {
		trace := filepath.Join(t.TempDir(), "trace.txt")
		if err := os.WriteFile(trace, setHeader(t, func(h *host.Header) { h.Host = c.host })(b), 0o644); err != nil {
			t.Fatal(err)
		}
		e := newReportEnv(t, trace, failCheck)
		e.deps.tool = func() viewer.ReportTool { return viewer.ReportTool{ModuleVersion: c.mod, OS: "plan9", Arch: "mips"} }
		out := filepath.Join(t.TempDir(), "bundle")
		if rc, _, se := e.run(t, "-o", out, trace); rc != 0 {
			t.Fatalf("host %q, module %q: exit %d: %s", c.host, c.mod, rc, se)
		}
		tool := readDoc(t, out).Tool
		if tool.Host != c.host || tool.ModuleVersion != c.mod || tool.InstallVersion != c.install || tool.OS != "plan9" || tool.Arch != "mips" {
			t.Errorf("host %q, module version %q: tool %+v, want install_version %q", c.host, c.mod, tool, c.install)
		}
	}
}

// TestReportRepoURL: userinfo is stripped from the repo URL, from git and
// from -repo alike.
func TestReportRepoURL(t *testing.T) {
	trace := reportFixture(t)
	for _, c := range []struct{ in, want string }{
		{"https://user:secret@example.com/a/b.git", "https://example.com/a/b.git"},
		{"https://token@example.com/a/b", "https://example.com/a/b"},
		{"ssh://git:pw@example.com:22/a/b", "ssh://example.com:22/a/b"},
		{"https://example.com/a/b", "https://example.com/a/b"},
		{"https://example.com/a/b@v1", "https://example.com/a/b@v1"},
		{"git@example.com:a/b.git", "git@example.com:a/b.git"},
	} {
		for _, via := range []string{"git", "-repo"} {
			e := newReportEnv(t, trace, failCheck)
			args := []string{"-o", filepath.Join(t.TempDir(), "bundle")}
			if via == "git" {
				e.git.repo = c.in
			} else {
				e.git.repo = "https://other.example.com/x"
				args = append(args, "-repo", c.in)
			}
			if rc, _, se := e.run(t, append(args, trace)...); rc != 0 {
				t.Fatalf("%s %q: exit %d: %s", via, c.in, rc, se)
			}
			if got := readDoc(t, args[1]).Repo; got != c.want {
				t.Errorf("%s %q: repo %q, want %q", via, c.in, got, c.want)
			}
		}
	}
}

// TestReportGitFacts: every git call names the package directory (the fake
// git answers another commit for any other directory); dirty follows
// status; -repo and -commit override.
func TestReportGitFacts(t *testing.T) {
	trace := reportFixture(t)
	other := "0000000000000000000000000000000000000abc"
	for _, c := range []struct {
		name, status string
		args         []string
		commit, repo string
		dirty        bool
	}{
		{"clean", "", nil, testCommit, testRepo, false},
		{"dirty", " M classify_test.go\n", nil, testCommit, testRepo, true},
		{"-commit", "", []string{"-commit", other}, other, testRepo, false},
		{"-repo", "", []string{"-repo", "https://example.org/r"}, testCommit, "https://example.org/r", false},
	} {
		e := newReportEnv(t, trace, failCheck)
		e.git.status = c.status
		out := filepath.Join(t.TempDir(), "bundle")
		if rc, _, se := e.run(t, append(append([]string{"-o", out}, c.args...), trace)...); rc != 0 {
			t.Fatalf("%s: exit %d: %s", c.name, rc, se)
		}
		doc := readDoc(t, out)
		if doc.Commit != c.commit || doc.Repo != c.repo || doc.Dirty != c.dirty {
			t.Errorf("%s: commit %s repo %s dirty %v; want %s %s %v", c.name, doc.Commit, doc.Repo, doc.Dirty, c.commit, c.repo, c.dirty)
		}
		if len(e.git.calls) == 0 {
			t.Errorf("%s: git was never called", c.name)
		}
		for _, a := range e.git.calls {
			if len(a) < 2 || a[0] != "-C" || a[1] != e.git.pkgDir {
				t.Errorf("%s: git %q does not name the package directory %s", c.name, a, e.git.pkgDir)
			}
		}
	}
}

// TestReportScrubsHostPaths: one row per blanked header path; the
// recording machine's path is in neither run.json nor trace.txt, and the
// body's sha256 is the recording's.
func TestReportScrubsHostPaths(t *testing.T) {
	trace := reportFixture(t)
	h, body := readTrace(t, trace)
	e := newReportEnv(t, trace, failCheck)
	out := filepath.Join(t.TempDir(), "bundle")
	if rc, _, se := e.run(t, "-o", out, trace); rc != 0 {
		t.Fatalf("exit %d: %s", rc, se)
	}
	doc, err := os.ReadFile(filepath.Join(out, bundleName(roleDoc)))
	if err != nil {
		t.Fatal(err)
	}
	tr, err := os.ReadFile(filepath.Join(out, bundleName(roleTrace)))
	if err != nil {
		t.Fatal(err)
	}
	bh, bbody, err := host.ReadTraceFile(tr, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range hostPathKeys {
		v := h.Exec[k]
		if v == "" || !filepath.IsAbs(v) {
			t.Errorf("precondition: the recording's %s is %q, want a host path", k, v)
			continue
		}
		if bytes.Contains(doc, []byte(v)) || bytes.Contains(tr, []byte(v)) {
			t.Errorf("the recording's %s %s is in the bundle", k, v)
		}
		if got, ok := bh.Exec[k]; !ok || got != "" {
			t.Errorf("bundle trace %s = %q (present %v), want present and blank", k, got, ok)
		}
	}
	if h.Replay == "" || bh.Replay != "" {
		t.Errorf("replay command: recorded %q, bundle %q; want it dropped", h.Replay, bh.Replay)
	}
	if sha256.Sum256(bbody) != sha256.Sum256(body) || bh.TraceSHA256 != h.TraceSHA256 {
		t.Errorf("the bundle's trace body differs from the recording's")
	}
}

// TestReportDescribesWrittenFiles: files holds each written file's own
// sha256 and size; for a trace over the cap whose header held long host
// paths, the stored cut is Cut of the written trace.txt.
func TestReportDescribesWrittenFiles(t *testing.T) {
	trace := reportFixture(t)
	h, body := readTrace(t, trace)
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 200), strings.Repeat("e", 200))
	if err := os.MkdirAll(long, 0o755); err != nil {
		t.Fatal(err)
	}
	wb, err := os.ReadFile(h.Exec["wasm"])
	if err != nil {
		t.Fatal(err)
	}
	h.Exec = mapCopy(h.Exec)
	h.Exec["wasm"] = filepath.Join(long, "x.test.wasm")
	if err := os.WriteFile(h.Exec["wasm"], wb, 0o644); err != nil {
		t.Fatal(err)
	}
	var big bytes.Buffer
	big.Write(body)
	for big.Len() <= 5<<20 {
		big.WriteString(strings.Repeat("x", 99) + "\n")
	}
	tr := writeTraceFile(t, h, big.Bytes())
	e := newReportEnv(t, tr, failCheck)
	out := filepath.Join(t.TempDir(), "bundle")
	if rc, _, se := e.run(t, "-o", out, tr); rc != 0 {
		t.Fatalf("exit %d: %s", rc, se)
	}
	doc := readDoc(t, out)
	i := 0
	for _, f := range bundleFiles {
		b, err := os.ReadFile(filepath.Join(out, f.name))
		if f.role == roleDoc {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if i >= len(doc.Files) || doc.Files[i] != fileRow(f.name, b) {
			t.Errorf("files row %d is not %s as written", i, f.name)
		}
		i++
	}
	written, err := os.ReadFile(filepath.Join(out, bundleName(roleTrace)))
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := os.ReadFile(tr)
	if err != nil {
		t.Fatal(err)
	}
	if c := viewer.Cut(recorded); c == viewer.Cut(written) || c.TailBytes == 0 {
		t.Fatalf("precondition: the scrub does not move the cut (%+v), or the trace is not cut", c)
	}
	if doc.Trace != viewer.Cut(written) {
		t.Errorf("trace %+v, want Cut of the written trace.txt %+v", doc.Trace, viewer.Cut(written))
	}
}

func mapCopy(m map[string]string) map[string]string {
	c := make(map[string]string, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

// TestReportBundleDeterministic: the same inputs twice, under two temporary
// parents and with many exec and env keys, give byte-identical files.
func TestReportBundleDeterministic(t *testing.T) {
	trace := reportFixture(t)
	h, body := readTrace(t, trace)
	h.Exec = mapCopy(h.Exec)
	for _, k := range []string{"zz", "aa", "mm", "bb", "yy", "cc"} {
		h.Exec[k] = "v-" + k
	}
	h.Env = append(append([]string{}, h.Env...), "ZED=1", "ALPHA=2", "MID=3")
	tr := writeTraceFile(t, h, body)
	var bundles [2]map[string][]byte
	for i := range bundles {
		e := newReportEnv(t, tr, failCheck)
		out := filepath.Join(t.TempDir(), "b", "bundle")
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			t.Fatal(err)
		}
		if rc, _, se := e.run(t, "-o", out, tr); rc != 0 {
			t.Fatalf("exit %d: %s", rc, se)
		}
		bundles[i] = map[string][]byte{}
		for _, f := range bundleFiles {
			if b, err := os.ReadFile(filepath.Join(out, f.name)); err == nil {
				bundles[i][f.name] = b
			}
		}
	}
	if len(bundles[0]) != 4 {
		t.Fatalf("bundle has %d files, want 4", len(bundles[0]))
	}
	for name, b := range bundles[0] {
		if !bytes.Equal(b, bundles[1][name]) {
			t.Errorf("%s differs between two runs", name)
		}
	}
}

// TestReportWritesNoHTML: every file report writes is a bundleFiles row,
// and none starts with "<".
func TestReportWritesNoHTML(t *testing.T) {
	trace := reportFixture(t)
	e := newReportEnv(t, trace, failCheck)
	parent := t.TempDir()
	out := filepath.Join(parent, "bundle")
	if rc, _, se := e.run(t, "-o", out, trace); rc != 0 {
		t.Fatalf("exit %d: %s", rc, se)
	}
	if l := leftovers(t, parent, "bundle"); len(l) != 0 {
		t.Errorf("report left %q beside the bundle", l)
	}
	ents, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range bundleFiles {
		names = append(names, f.name)
	}
	for _, en := range ents {
		if !contains(names, en.Name()) {
			t.Errorf("report wrote %s, not a bundleFiles row", en.Name())
			continue
		}
		b, err := os.ReadFile(filepath.Join(out, en.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(bytes.TrimLeft(b, " \t\r\n"), []byte("<")) {
			t.Errorf("%s starts with <", en.Name())
		}
	}
}

// TestReportCutOutput: the output is whole up to its cap, else its first
// and last lines and the count between.
func TestReportCutOutput(t *testing.T) {
	small := []string{"a", "b"}
	if got := cutOutput(small); got != (viewer.ReportText{Head: "a\nb"}) {
		t.Errorf("small output: %+v", got)
	}
	var lines []string
	for i := 0; i < 10000; i++ {
		lines = append(lines, fmt.Sprintf("%0199d", i))
	}
	got := cutOutput(lines)
	head, tail := strings.Count(got.Head, "\n")+1, strings.Count(got.Tail, "\n")+1
	if head != outputEdgeLines || tail != outputEdgeLines || got.OmittedLines != int64(len(lines)-2*outputEdgeLines) {
		t.Errorf("cut: %d head lines, %d tail lines, %d omitted", head, tail, got.OmittedLines)
	}
	if !strings.HasPrefix(got.Head, lines[0]) || !strings.HasSuffix(got.Tail, lines[len(lines)-1]) {
		t.Errorf("cut does not keep the first and the last line")
	}
	if len(got.Head) > outputCap/2 || len(got.Tail) > outputCap/2 {
		t.Errorf("cut parts %d and %d bytes, over %d", len(got.Head), len(got.Tail), outputCap/2)
	}
}

// cutLine is a line of n bytes counting its newline.
func cutLine(n int) string { return strings.Repeat("x", n-1) }

// cutLines is n lines of 2 bytes each, counting the newline.
func cutLines(n int) []string {
	l := make([]string, n)
	for i := range l {
		l[i] = "y"
	}
	return l
}

// TestReportCutBoundaries: each condition of cutOutput at -1, 0 and +1 of
// its bound, the other conditions slack. The whole output (bytes, newlines
// counted) at outputCap; the head's and the tail's bytes at outputCap/2,
// with a line over half the cap on the other side and in the middle; the
// head's and the tail's line counts at outputEdgeLines, with 2-byte lines
// and a line over half the cap in the middle. The whole-output rows use one
// line, or two that split the cap. The loops' other bounds (h < len(lines),
// t < len(lines)-h) cannot bind on a cut output: if one side reached every
// line, head and tail would together hold the whole output in at most
// outputCap bytes, so it would not have been cut.
func TestReportCutBoundaries(t *testing.T) {
	big := cutLine(outputCap/2 + 100)
	type cutCase struct {
		name  string
		lines []string
		h, t  int // head and tail lines kept; -1, -1 = whole
	}
	cases := []cutCase{
		{"whole cap-1", []string{cutLine(outputCap - 1)}, -1, -1},
		{"whole cap", []string{cutLine(outputCap)}, -1, -1},
		{"whole cap+1", []string{cutLine(outputCap + 1)}, 0, 0},
		{"two lines, whole cap", []string{cutLine(outputCap / 2), cutLine(outputCap / 2)}, -1, -1},
		{"two lines, whole cap+1", []string{cutLine(outputCap / 2), cutLine(outputCap/2 + 1)}, 1, 0},
	}
	for _, d := range []int{-1, 0, 1} {
		n := outputCap/2 + d
		fits := 0
		if d <= 0 {
			fits = 1
		}
		edge := min(outputEdgeLines+d, outputEdgeLines)
		cases = append(cases,
			cutCase{fmt.Sprintf("head bytes half cap%+d", d), []string{cutLine(n), big, big}, fits, 0},
			cutCase{fmt.Sprintf("tail bytes half cap%+d", d), []string{big, big, cutLine(n)}, 0, fits},
			cutCase{fmt.Sprintf("head lines edge%+d", d), append(append(cutLines(outputEdgeLines+d), big, big), cutLines(5)...), edge, 5},
			cutCase{fmt.Sprintf("tail lines edge%+d", d), append(append(cutLines(5), big, big), cutLines(outputEdgeLines+d)...), 5, edge},
		)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := cutOutput(c.lines)
			if c.h < 0 {
				if got != (viewer.ReportText{Head: strings.Join(c.lines, "\n")}) {
					t.Errorf("want the output whole; got %d head bytes, %d tail bytes, %d omitted", len(got.Head), len(got.Tail), got.OmittedLines)
				}
				return
			}
			wantText := viewer.ReportText{
				Head:         strings.Join(c.lines[:c.h], "\n"),
				Tail:         strings.Join(c.lines[len(c.lines)-c.t:], "\n"),
				OmittedLines: int64(len(c.lines) - c.h - c.t),
			}
			if got != wantText {
				t.Errorf("got %d head bytes, %d tail bytes, %d omitted; want %d head lines, %d tail lines, %d omitted",
					len(got.Head), len(got.Tail), got.OmittedLines, c.h, c.t, wantText.OmittedLines)
			}
		})
	}
}

// bundleNameRE matches a bundle file name as a word of a string.
func bundleNameRE(name string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_.])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_])`)
}

// bundleNameLits lists the string literals of src outside the bundleFiles
// composite literal that name a bundle file.
func bundleNameLits(t *testing.T, name, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var table ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == "bundleFiles" && len(vs.Values) == 1 {
			table = vs.Values[0]
		}
		return true
	})
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if n == table {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, _ := strconv.Unquote(lit.Value)
		for _, bf := range bundleFiles {
			if bundleNameRE(bf.name).MatchString(s) {
				out = append(out, fmt.Sprintf("%s: %s", fset.Position(lit.Pos()), lit.Value))
			}
		}
		return true
	})
	return out
}

// TestBundleFileNamesOnlyInTable: no string literal outside the
// bundleFiles table names a bundle file, in report.go, bundle.go and
// serve.go; and
// the check finds one planted outside it (and not one inside).
func TestBundleFileNamesOnlyInTable(t *testing.T) {
	for _, f := range []string{"report.go", "bundle.go", "serve.go"} {
		b, err := os.ReadFile(filepath.Join(testWd, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range bundleNameLits(t, f, string(b)) {
			t.Errorf("a bundle file name outside bundleFiles: %s", l)
		}
	}
	planted := "package p\nvar bundleFiles = []x{{\"run.json\"}, {\"zoneinfo\"}}\nvar a = \"bad trace.txt\"\nvar b = \"zoneinfo_sha256\"\nvar c = \"dir/test.wasm\"\n"
	if got := bundleNameLits(t, "planted.go", planted); len(got) != 2 {
		t.Errorf("planted source: found %q, want the trace.txt and test.wasm literals", got)
	}
}

// twoByteText is a valid UTF-8 string of exactly n bytes: two-byte runes as
// far as they fit, so its rune count is about half its byte count.
func twoByteText(n int) string {
	return strings.Repeat("é", n/2) + strings.Repeat("x", n%2)
}

// analysisDoc is the analysis of the bundle report wrote in out, as its
// reader sees it, and whether run.json holds the key: a present analysis is
// a key, none is no key (never an empty one, which the reader refuses).
func analysisDoc(t *testing.T, out string) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, bundleName(roleDoc)))
	if err != nil {
		t.Fatal(err)
	}
	return readDoc(t, out).Analysis, bytes.Contains(raw, []byte(`"analysis"`))
}

// analysisFix is TestReportAnalysisFlag's setup: the fixture's trace copied
// into a directory of its own (files can sit beside it, and the default -o,
// report beside the trace, lands there), and a directory for analysis files.
type analysisFix struct {
	trace string // the fixture's trace, copied
	dir   string // its directory
	adir  string // where analysis files are written
	sub   string // a directory under adir, for the row that gives a directory
}

// write writes text to a file of its own under adir and returns its path.
func (f analysisFix) write(t *testing.T, name, text string) string {
	t.Helper()
	p := filepath.Join(f.adir, name)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// env is a report environment whose bundle check counts its calls in checks
// and reports a reproduced plain failure.
func (f analysisFix) env(t *testing.T, checks *int) *reportEnv {
	t.Helper()
	return newReportEnv(t, f.trace, func(string, io.Writer, io.Writer) (int, outcome) {
		*checks++
		return 1, outcome{Class: clsFail}
	})
}

// TestReportAnalysisFlag is RR3 at the command. -analysis keeps its file's
// text as it is, under the document reader's limits (viewer.CheckAnalysis):
// each refusal is exit 2 before anything is written, with no -o and no
// temporary sibling, the check never run and the file unchanged. Without the
// flag the document has no analysis, even with files beside the trace and
// environment variables that look like one.
func TestReportAnalysisFlag(t *testing.T) {
	b, err := os.ReadFile(reportFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	f := analysisFix{dir: t.TempDir(), adir: t.TempDir()}
	f.trace = filepath.Join(f.dir, "trace.txt")
	if err := os.WriteFile(f.trace, b, 0o644); err != nil {
		t.Fatal(err)
	}
	f.sub = filepath.Join(f.adir, "sub")
	if err := os.Mkdir(f.sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Run("file", f.files)
	t.Run("default -o", f.defaultOut)
	t.Run("spelling", f.spellings)
	t.Run("no flag", f.noFlag)
}

// files: -analysis FILE for each shape of file. One that passes is kept as
// it is; one that fails is refused before anything is written.
func (f analysisFix) files(t *testing.T) {
	max := viewer.MaxAnalysisBytes
	over := fmt.Sprintf("the analysis is %d bytes, over the %d-byte limit", max+1, max)
	for _, c := range []struct {
		name string
		text string // the file's text
		want string // "" = accepted; else in the refusal
		path string // set: a path that is not a text file (the directory, a missing file)
	}{
		{"one line", "The read raced the append.\n", "", ""},
		{"CRLF line ends", "line one\r\nline two\r\n", "", ""},
		{"a trailing space and a comment", "line  \n# not a heading, prose\n", "", ""},
		{"leading and trailing empty lines", "\n\nline\n\n", "", ""},
		{"a NUL and multi-byte text", "a\x00b é世\n", "", ""},
		{"a tab", "a\tb", "", ""},
		{"limit - 1", strings.Repeat("x", max-1), "", ""},
		{"limit", strings.Repeat("x", max), "", ""},
		{"two-byte runes at the limit", twoByteText(max), "", ""},
		{"limit + 1", strings.Repeat("x", max+1), over, ""},
		{"two-byte runes at limit + 1", twoByteText(max + 1), over, ""},
		// Read only to the limit + 1; the size printed is the file's.
		{"limit + 1 KiB", strings.Repeat("x", max+1024), fmt.Sprintf("the analysis is %d bytes, over the %d-byte limit", max+1024, max), ""},
		{"empty", "", "the analysis is empty or holds no visible character", ""},
		{"white space only", " \t\r\n", "the analysis is empty or holds no visible character", ""},
		{"a byte order mark only", "\ufeff", "the analysis is empty or holds no visible character", ""},
		{"not UTF-8", "a\xffb", "the analysis is not valid UTF-8", ""},
		{"the text 0", "0", `the analysis is "0", which a page reads as no analysis`, ""},
		{"0 and a newline", "0\n", "", ""},
		{"00", "00", "", ""},
		{"a directory", "", "the analysis file:", f.sub},
		{"a missing file", "", "the analysis file:", filepath.Join(f.adir, "missing")},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := c.path
			if path == "" {
				path = f.write(t, "analysis.txt", c.text)
			}
			checks := 0
			e := f.env(t, &checks)
			parent := t.TempDir()
			out := filepath.Join(parent, "bundle")
			rc, so, se := e.run(t, "-analysis", path, "-o", out, f.trace)
			switch {
			case c.want == "" && rc != 0:
				t.Fatalf("exit %d\n%s%s", rc, so, se)
			case c.want == "":
				if text, key := analysisDoc(t, out); text != c.text || !key {
					t.Errorf("run.json analysis = %q (key %v), want the file's %d bytes as they are", text, key, len(c.text))
				}
			case rc != 2 || !strings.Contains(se, "-analysis "+path+": "+c.want):
				t.Errorf("exit %d, stderr %q; want exit 2 and %q", rc, se, "-analysis "+path+": "+c.want)
			case checks != 0:
				t.Errorf("the bundle check ran %d times", checks)
			}
			if c.want == "" {
				return
			}
			// Nothing is written beside -o, nor with the default -o (report
			// beside the trace); the file is not touched.
			if l := leftovers(t, parent); len(l) != 0 {
				t.Errorf("report left %q", l)
			}
			if rc, _, _ := e.run(t, "-analysis", path, f.trace); rc != 2 {
				t.Errorf("default -o: exit %d, want 2", rc)
			}
			if l := leftovers(t, f.dir, "trace.txt"); len(l) != 0 {
				t.Errorf("beside the trace report left %q", l)
			}
			if c.path == "" {
				if got, err := os.ReadFile(path); err != nil || string(got) != c.text {
					t.Errorf("the analysis file is now %q, %v", got, err)
				}
			}
		})
	}
}

// defaultOut: with no -o, the bundle lands beside the trace with the analysis.
func (f analysisFix) defaultOut(t *testing.T) {
	path := f.write(t, "analysis.txt", "kept as the file holds it\n")
	checks := 0
	rc, so, se := f.env(t, &checks).run(t, "-analysis", path, f.trace)
	if rc != 0 {
		t.Fatalf("exit %d\n%s%s", rc, so, se)
	}
	if text, key := analysisDoc(t, filepath.Join(f.dir, "report")); text != "kept as the file holds it\n" || !key {
		t.Errorf("analysis %q (key %v)", text, key)
	}
	if err := os.RemoveAll(filepath.Join(f.dir, "report")); err != nil {
		t.Fatal(err)
	}
}

// spellings: the flag's spellings. An empty value names no file and is
// refused before anything is written (exit 2), never read as no analysis.
func (f analysisFix) spellings(t *testing.T) {
	path := f.write(t, "analysis.txt", "kept as the file holds it\n")
	kept := "kept as the file holds it\n"
	noFile := "-analysis names no file"
	for _, c := range []struct {
		name string
		args []string
		text string // "" = no analysis
		want string // "" = exit 0; else exit 2 with this in stderr
	}{
		{"-analysis F", []string{"-analysis", path}, kept, ""},
		{"-analysis=F", []string{"-analysis=" + path}, kept, ""},
		{"--analysis F", []string{"--analysis", path}, kept, ""},
		{"--analysis=F", []string{"--analysis=" + path}, kept, ""},
		{"-analysis with an empty value", []string{"-analysis", ""}, "", noFile},
		{"-analysis= with an empty value", []string{"-analysis="}, "", noFile},
		{"--analysis= with an empty value", []string{"--analysis="}, "", noFile},
		{"an empty value after a file", []string{"-analysis", path, "-analysis", ""}, "", noFile},
		{"not given", nil, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			out := filepath.Join(parent, "bundle")
			checks := 0
			rc, so, se := f.env(t, &checks).run(t, append(append([]string{"-o", out}, c.args...), f.trace)...)
			if c.want != "" {
				if rc != 2 || !strings.Contains(se, c.want) || checks != 0 {
					t.Errorf("exit %d, %d checks, stderr %q; want exit 2, no check and %q", rc, checks, se, c.want)
				}
				if l := leftovers(t, parent); len(l) != 0 {
					t.Errorf("report left %q", l)
				}
				return
			}
			if rc != 0 {
				t.Fatalf("exit %d\n%s%s", rc, so, se)
			}
			if text, key := analysisDoc(t, out); text != c.text || key != (c.text != "") {
				t.Errorf("analysis %q (key %v), want %q", text, key, c.text)
			}
		})
	}
}

// noFlag: without the flag the document has no analysis, even with files
// beside the trace and environment variables that look like one, each
// holding another text. The trace is copied once more, so the decoys stay
// out of dir.
func (f analysisFix) noFlag(t *testing.T) {
	b, err := os.ReadFile(f.trace)
	if err != nil {
		t.Fatal(err)
	}
	nf := f
	nf.dir = t.TempDir()
	nf.trace = filepath.Join(nf.dir, "trace.txt")
	if err := os.WriteFile(nf.trace, b, 0o644); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for _, name := range []string{"analysis", "analysis.txt", "analysis.md", "trace.txt.analysis", "ANALYSIS"} {
		texts[name] = "decoy in " + name
		if err := os.WriteFile(filepath.Join(nf.dir, name), []byte(texts[name]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"ANALYSIS", "MANGOSIM_ANALYSIS", "REPORT_ANALYSIS", "MANGOSIM_REPORT_ANALYSIS", "MANGOSIM_ANALYSIS_FILE"} {
		texts[name] = "decoy in " + name
		t.Setenv(name, nf.write(t, name, texts[name]))
	}
	out := filepath.Join(t.TempDir(), "bundle")
	checks := 0
	rc, so, se := nf.env(t, &checks).run(t, "-o", out, nf.trace)
	if rc != 0 {
		t.Fatalf("exit %d\n%s%s", rc, so, se)
	}
	if text, key := analysisDoc(t, out); text != "" || key {
		t.Errorf("without -analysis the document holds %q (key %v)", text, key)
	}
	raw, err := os.ReadFile(filepath.Join(out, bundleName(roleDoc)))
	if err != nil {
		t.Fatal(err)
	}
	for _, decoy := range texts {
		if bytes.Contains(raw, []byte(decoy)) {
			t.Errorf("run.json holds the decoy %q", decoy)
		}
	}
}

// reportImportsAllowed is every import report.go and bundle.go may have:
// no network package, no os/exec, no clock.
var reportImportsAllowed = map[string]bool{
	"bytes": true, "context": true, "crypto/sha256": true, "encoding/hex": true, "encoding/json": true, "errors": true,
	"flag": true, "fmt": true, "io": true, "io/fs": true, "os": true, "path/filepath": true, "regexp": true, "runtime": true,
	"runtime/debug": true, "sort": true, "strconv": true, "strings": true, "go.escoza.com/mangosim/host": true, "go.escoza.com/mangosim/viewer": true,
	// replayBundle takes the capture's parsed setting (keepdisk 4a): the package reads no clock, no network and no os/exec.
	"go.escoza.com/mangosim/internal/diskkeep": true,
}

// httpClientAllowed lists the non-test cmd/mangosim files that may import
// net/http: serve.go, which serves. The tool cannot call out (no client).
var httpClientAllowed = map[string]bool{"serve.go": true}

// importProblems checks one parsed source file of cmd/mangosim. In report.go
// and bundle.go the environment is read in one place, the getenv
// resolveExecMount takes: the analysis comes from the -analysis file and
// nowhere else (RR3).
func importProblems(name string, f *ast.File) []string {
	var probs []string
	strict := name == "report.go" || name == "bundle.go"
	// getenv is the one environment read allowed: an argument of a
	// resolveExecMount call.
	getenv := map[ast.Expr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && len(c.Args) == 3 {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "resolveExecMount" {
				getenv[c.Args[2]] = true
			}
		}
		return true
	})
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if strict && !reportImportsAllowed[p] {
			probs = append(probs, fmt.Sprintf("%s imports %s, not in reportImportsAllowed", name, p))
		}
		if p == "net/http" && !httpClientAllowed[name] {
			probs = append(probs, fmt.Sprintf("%s imports net/http", name))
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		switch {
		case strict && x.Name == "os" && !getenv[sel] && (sel.Sel.Name == "Getenv" || sel.Sel.Name == "LookupEnv" || sel.Sel.Name == "Environ"):
			probs = append(probs, fmt.Sprintf("%s reads the environment with os.%s outside resolveExecMount", name, sel.Sel.Name))
		case strict && x.Name == "time" && sel.Sel.Name == "Now":
			probs = append(probs, name+" calls time.Now")
		case x.Name == "http" && (sel.Sel.Name == "Get" || sel.Sel.Name == "Post" || sel.Sel.Name == "Head" || sel.Sel.Name == "Client" || sel.Sel.Name == "NewRequest" || sel.Sel.Name == "DefaultClient"):
			probs = append(probs, fmt.Sprintf("%s refers to http.%s", name, sel.Sel.Name))
		}
		return true
	})
	return probs
}

// TestReportImports: by the parsed source, report.go and bundle.go import
// only reportImportsAllowed and call no time.Now; no non-test file of
// cmd/mangosim refers to an HTTP client or imports net/http without a row.
// Planted sources show each check fires.
func TestReportImports(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(testWd, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := 0
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(p)
		if name == "report.go" || name == "bundle.go" {
			seen++
		}
		for _, pr := range importProblems(name, f) {
			t.Error(pr)
		}
	}
	if seen != 2 {
		t.Fatalf("read %d of report.go and bundle.go", seen)
	}
	for _, c := range []struct{ name, src string }{
		{"report.go", "package p\nimport \"net\"\n"},
		{"bundle.go", "package p\nimport \"os/exec\"\n"},
		{"report.go", "package p\nimport \"time\"\nvar _ = time.Now()\n"},
		{"report.go", "package p\nimport \"os\"\nvar _ = os.Getenv(\"X\")\n"},
		{"bundle.go", "package p\nimport \"os\"\nvar _ = os.LookupEnv\n"},
		{"report.go", "package p\nimport \"os\"\nvar _ = os.Environ\n"},
		{"other.go", "package p\nimport \"net/http\"\n"},
		{"other.go", "package p\nvar _ = http.Get\n"},
		{"other.go", "package p\nvar _ http.Client\n"},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), c.name, c.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(importProblems(c.name, f)) == 0 {
			t.Errorf("planted %s %q: no problem found", c.name, c.src)
		}
	}
	f, _ := parser.ParseFile(token.NewFileSet(), "other.go", "package p\nimport \"time\"\nconst s = \"use net.Dial or http.Get\"\nvar _ = time.Now\n", 0)
	if f != nil {
		if p := importProblems("other.go", f); len(p) != 0 {
			t.Errorf("help text and another file's clock counted: %q", p)
		}
	}
	// The one allowed read: resolveExecMount's getenv.
	f, _ = parser.ParseFile(token.NewFileSet(), "report.go", "package p\nimport \"os\"\nfunc f(h int) { resolveExecMount(\"t\", h, os.Getenv) }\n", 0)
	if f == nil {
		t.Fatal("the getenv source does not parse")
	}
	if p := importProblems("report.go", f); len(p) != 0 {
		t.Errorf("resolveExecMount's getenv counted: %q", p)
	}
}

// TestReportOutInsidePackageDir (BH1, report -o): an -o whose parent is in
// the package directory's snapshot is refused before anything is written:
// exit 2, the -o text, the bundle check never run, and neither -o nor its
// temporary sibling exists. The rows: a bundle in the package directory
// (absolute, and relative from it as a user types it), the package's
// mangosim-out itself (its parent, the package directory, is what counts),
// and a symlink outside the package that points into it. Under the package's
// mangosim-out and outside the package, the bundle is written.
func TestReportOutInsidePackageDir(t *testing.T) {
	trace := reportFixture(t)
	pkg := filepath.Join(testWd, classifyDir)
	const name = "bh1-report-o-bundle"
	link := filepath.Join(t.TempDir(), "pkg-link")
	if err := os.Symlink(pkg, link); err != nil {
		t.Fatal(err)
	}
	pkgOut := filepath.Join(pkg, "mangosim-out")
	for _, c := range []struct {
		name   string
		o      string // the -o given
		target string // where the bundle would land; "" = o
		ok     bool   // the bundle is written
	}{
		{"in the package directory", filepath.Join(pkg, name), filepath.Join(pkg, name), false},
		{"relative, from the package directory", name, filepath.Join(pkg, name), false},
		{"the package's mangosim-out itself", pkgOut, pkgOut, false},
		{"a symlink outside it that points into it", filepath.Join(link, name), filepath.Join(pkg, name), false},
		{"under the package's mangosim-out", filepath.Join(pkgOut, name), filepath.Join(pkgOut, name), true},
		{"outside the package", filepath.Join(t.TempDir(), name), "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.target == "" {
				c.target = c.o
			}
			if _, err := os.Lstat(c.target); err == nil {
				t.Skipf("%s exists already (left by another run); remove it", c.target)
			}
			if c.ok && strings.HasPrefix(c.target, pkgOut+string(filepath.Separator)) {
				if _, err := os.Stat(pkgOut); errors.Is(err, os.ErrNotExist) {
					if err := os.Mkdir(pkgOut, 0o755); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { os.RemoveAll(pkgOut) })
				}
			}
			parent := filepath.Dir(c.target)
			sibs := filepath.Join(parent, "."+filepath.Base(c.target)+".tmp-*")
			t.Cleanup(func() {
				os.RemoveAll(c.target)
				tmps, _ := filepath.Glob(sibs)
				for _, p := range tmps {
					os.RemoveAll(p)
				}
			})
			checks := 0
			e := newReportEnv(t, trace, func(d string, so, se io.Writer) (int, outcome) { checks++; return failCheck(d, so, se) })
			rc, so, se := e.run(t, "-o", c.o, trace)
			if c.ok {
				if rc != 0 || checks != 1 {
					t.Fatalf("exit %d, %d checks\n%s%s; want 0 and one check", rc, checks, so, se)
				}
				if readDoc(t, c.target).Class != clsFail {
					t.Errorf("the bundle in %s is not the run's", c.target)
				}
				return
			}
			// The run's mount is the module root around the fixture (a
			// package of the checkout), so the refusal names the module
			// root; the package directory is inside it, and every row's -o
			// is too.
			want := "mangosim report: -o " + filepath.Clean(c.o) + " is inside the module root "
			// The refusal names the default -o (beside the trace, out of the
			// package directory here), a directory that would be accepted.
			defaults := "-o " + filepath.Join(filepath.Dir(trace), "report") + ", the default, would do"
			if rc != 2 || checks != 0 || !strings.HasPrefix(se, want) || !strings.Contains(se, "or under a mangosim-out directory") || !strings.Contains(se, defaults) {
				t.Errorf("exit %d, %d checks, stderr %q; want 2, no check, %q and the default named (%s)", rc, checks, se, want, defaults)
			}
			if _, err := os.Lstat(c.target); err == nil {
				t.Errorf("%s was written", c.target)
			}
			if tmps, _ := filepath.Glob(sibs); len(tmps) != 0 {
				t.Errorf("left %q", tmps)
			}
		})
	}
}

// endlessReader is an analysis file with no end: it counts the bytes it
// hands out, and errors once past twice the limit, so a read with no bound
// fails the test instead of filling memory.
type endlessReader struct{ n int64 }

func (r *endlessReader) Read(p []byte) (int, error) {
	if r.n > 2*(viewer.MaxAnalysisBytes+1) {
		return 0, errors.New("read past twice the analysis limit")
	}
	for i := range p {
		p[i] = 'x'
	}
	r.n += int64(len(p))
	return len(p), nil
}

// TestReadAnalysisBounded: -analysis reads at most the limit and one byte.
// A file with no end is refused with the limit, and with its size only when
// a stat says it is over; /dev/zero through the command is refused the same
// way, with nothing written.
func TestReadAnalysisBounded(t *testing.T) {
	max := viewer.MaxAnalysisBytes
	unsized := fmt.Sprintf("the analysis is over the %d-byte limit", max)
	for _, c := range []struct {
		name string
		size int64 // what the stat said; -1 = not a regular file
		want string
	}{
		{"no stat", -1, unsized},
		{"a stat of the limit", int64(max), unsized},
		{"a stat of the limit + 1", int64(max) + 1, fmt.Sprintf("the analysis is %d bytes, over the %d-byte limit", max+1, max)},
		{"a stat of 1 TiB", 1 << 40, fmt.Sprintf("the analysis is %d bytes, over the %d-byte limit", int64(1)<<40, max)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &endlessReader{}
			_, err := readAnalysisFrom(r, c.size)
			if err == nil || err.Error() != c.want {
				t.Errorf("error %v, want %q", err, c.want)
			}
			if r.n != int64(max)+1 {
				t.Errorf("read %d bytes, want the limit + 1 (%d)", r.n, max+1)
			}
		})
	}
	t.Run("/dev/zero", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("/dev/zero is a Linux row")
		}
		trace := reportFixture(t)
		checks := 0
		e := newReportEnv(t, trace, func(d string, so, se io.Writer) (int, outcome) { checks++; return failCheck(d, so, se) })
		parent := t.TempDir()
		rc, _, se := e.run(t, "-analysis", "/dev/zero", "-o", filepath.Join(parent, "bundle"), trace)
		if want := "-analysis /dev/zero: " + unsized; rc != 2 || checks != 0 || !strings.Contains(se, want) {
			t.Errorf("exit %d, %d checks, stderr %q; want 2, no check and %q", rc, checks, se, want)
		}
		if l := leftovers(t, parent); len(l) != 0 {
			t.Errorf("left %q", l)
		}
	})
}
