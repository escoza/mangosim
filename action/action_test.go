// Package action holds the composite GitHub Action that runs a Go module's
// tests under mangosim exec (action.yml and its install, run, collect and
// enforce scripts) and the tests that check those files.
package action

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

type input struct {
	Description string  `yaml:"description"`
	Default     *string `yaml:"default"`
}

type step struct {
	Name  string            `yaml:"name"`
	ID    string            `yaml:"id"`
	If    string            `yaml:"if"`
	Uses  string            `yaml:"uses"`
	Run   string            `yaml:"run"`
	Shell string            `yaml:"shell"`
	Env   map[string]string `yaml:"env"`
	With  map[string]string `yaml:"with"`
}

type actionFile struct {
	Name        string           `yaml:"name"`
	Description string           `yaml:"description"`
	Author      string           `yaml:"author"`
	Inputs      map[string]input `yaml:"inputs"`
	Outputs     map[string]struct {
		Description string `yaml:"description"`
		Value       string `yaml:"value"`
	} `yaml:"outputs"`
	Runs struct {
		Using string `yaml:"using"`
		Steps []step `yaml:"steps"`
	} `yaml:"runs"`
}

func load(t *testing.T) *actionFile {
	t.Helper()
	b, err := os.ReadFile("action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var a actionFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		t.Fatalf("action.yml: %v", err)
	}
	return &a
}

var usesRE = regexp.MustCompile(`^actions/[a-z-]+@[0-9a-f]{40}$`)

var pinCommentRE = regexp.MustCompile(`@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)

var exprRE = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)

// TestActionStructure checks action.yml against the composite action schema
// (the parts the runner enforces) and against the scripts it calls.
func TestActionStructure(t *testing.T) {
	a := load(t)
	if a.Name == "" || a.Description == "" {
		t.Error("name and description are required")
	}
	if a.Runs.Using != "composite" {
		t.Errorf("runs.using = %q, want composite", a.Runs.Using)
	}
	if len(a.Runs.Steps) == 0 {
		t.Fatal("no steps")
	}
	for _, name := range []string{"packages", "seeds", "schedmode", "std", "fail-on"} {
		if _, ok := a.Inputs[name]; !ok {
			t.Errorf("missing input %q", name)
		}
	}
	if d := a.Inputs["fail-on"].Default; d == nil || *d != "stable-fail,flaky" {
		t.Errorf("fail-on default = %v, want stable-fail,flaky", d)
	}
	for n, in := range a.Inputs {
		if in.Description == "" {
			t.Errorf("input %s has no description", n)
		}
	}
	for n, o := range a.Outputs {
		if o.Description == "" || o.Value == "" {
			t.Errorf("output %s needs description and value", n)
		}
	}

	raw, _ := os.ReadFile("action.yml")
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.Contains(l, "uses: actions/") && !pinCommentRE.MatchString(l) {
			t.Errorf("action.yml: %q needs a full SHA and a trailing # vX.Y.Z comment", strings.TrimSpace(l))
		}
	}

	ids := map[string]bool{}
	envNames := map[string]bool{}
	var scripts []string
	for i, s := range a.Runs.Steps {
		where := fmt.Sprintf("step %d (%s)", i, s.Name)
		if (s.Run == "") == (s.Uses == "") {
			t.Errorf("%s: want exactly one of run and uses", where)
		}
		if s.Run != "" && s.Shell == "" {
			t.Errorf("%s: a composite run step needs shell", where)
		}
		if s.Uses != "" && !usesRE.MatchString(s.Uses) {
			t.Errorf("%s: uses %q; only actions/* basics pinned to a full commit SHA are allowed (nothing external, nothing published)", where, s.Uses)
		}
		// Inputs reach scripts through env only, never by substitution into run.
		for _, m := range exprRE.FindAllStringSubmatch(s.Run, -1) {
			if strings.Contains(m[1], "inputs.") {
				t.Errorf("%s: run references %s; pass inputs through env", where, m[0])
			}
		}
		if s.ID != "" {
			if ids[s.ID] {
				t.Errorf("%s: duplicate id %s", where, s.ID)
			}
			ids[s.ID] = true
		}
		for k := range s.Env {
			envNames[k] = true
		}
		all := s.Run + "\n" + s.If
		for _, v := range s.Env {
			all += "\n" + v
		}
		for _, v := range s.With {
			all += "\n" + v
		}
		for _, m := range exprRE.FindAllStringSubmatch(all, -1) {
			for _, ref := range regexp.MustCompile(`inputs\.([a-z-]+)`).FindAllStringSubmatch(m[1], -1) {
				if _, ok := a.Inputs[ref[1]]; !ok {
					t.Errorf("%s: references undeclared input %s", where, ref[1])
				}
			}
			for _, ref := range regexp.MustCompile(`steps\.([a-z]+)\.`).FindAllStringSubmatch(m[1], -1) {
				if !ids[ref[1]] {
					t.Errorf("%s: references step %s, which is not an earlier step with that id", where, ref[1])
				}
			}
		}
		for _, m := range regexp.MustCompile(`/([a-z]+\.sh)"`).FindAllStringSubmatch(s.Run, -1) {
			scripts = append(scripts, m[1])
		}
	}
	if len(scripts) == 0 {
		t.Error("no script is called")
	}
	for _, sc := range scripts {
		fi, err := os.Stat(sc)
		if err != nil {
			t.Errorf("script %s: %v", sc, err)
			continue
		}
		if fi.Mode()&0o111 == 0 {
			t.Errorf("script %s is not executable", sc)
		}
		if out, err := exec.Command("bash", "-n", sc).CombinedOutput(); err != nil {
			t.Errorf("bash -n %s: %v\n%s", sc, err, out)
		}
		// Every INPUT_* variable a script reads is wired from an input.
		b, _ := os.ReadFile(sc)
		for _, m := range regexp.MustCompile(`INPUT_[A-Z_]+`).FindAllString(string(b), -1) {
			if !envNames[m] {
				t.Errorf("script %s reads %s, which no step sets in env", sc, m)
			}
		}
	}
}

// TestInstallRef runs install_test.sh: install.sh's `mangosim-ref` handling,
// offline, against a local bare repository and a stand-in `go` (nothing is
// built). actions/checkout leaves one commit and no tags, so a tag or
// branch that is not in the checkout is fetched, one commit deep; one that
// origin does not have either is an error that names `fetch-depth: 0`.
func TestInstallRef(t *testing.T) {
	for _, tool := range []string{"bash", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	out, err := runInstallTest(installTestTimeout)
	if err != nil {
		t.Errorf("install_test.sh: %v\n%s", err, out)
	}
}

// installTestTimeout bounds one run of install_test.sh in TestInstallRef. A
// run takes seconds; past the bound the script is killed, so a fetch that
// hangs fails the test instead of hanging the package.
const installTestTimeout = 2 * time.Minute

// runInstallTest runs install_test.sh in the package directory, bounded by
// timeout, and returns its output and error. The deadline kills the script,
// but a process it started can outlive it holding the script's output (a
// fetch that hangs), and Wait would wait for that as long as it lasts:
// WaitDelay gives it a tenth of timeout more, then closes the pipes.
func runInstallTest(timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "install_test.sh")
	cmd.WaitDelay = timeout / 10
	out, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("still running after %s, killed: %w", timeout, err)
	}
	return out, err
}

// TestInstallRefHungFetch: a git that hangs (a fetch that never returns)
// ends the run of install_test.sh in an error at its deadline, not in a
// package that hangs. The real script runs with a stand-in git first on
// PATH, which answers nothing (its first call is mkorigin's init) until
// the test is over: its stop file exists, its directory is gone, or the
// test process is gone. The test's cleanup writes the stop file, then waits
// up to 5 s for every stand-in that started to leave an ack file, and fails
// if one did not. Killing the script leaves the stand-in holding the output,
// so a run that only killed the script would hang here.
func TestInstallRefHungFetch(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not found")
	}
	bin := t.TempDir()
	sd := t.TempDir()
	stop := filepath.Join(sd, "stop")
	t.Setenv("HUNG_GIT_TEST", fmt.Sprint(os.Getpid()))
	script := `#!/bin/sh
# A git that hangs until the test is over: its stop file, its directory or the test process gone.
echo $$ >> "` + filepath.Join(sd, "pids") + `"
i=0
while [ -d "` + sd + `" ] && [ ! -e "` + stop + `" ] && kill -0 "$HUNG_GIT_TEST" 2>/dev/null && [ $i -lt 3000 ]; do sleep 0.2; i=$((i + 1)); done
: > "` + sd + `/ack.$$"
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-first, so this one runs before the TempDir removals.
	t.Cleanup(func() {
		_ = os.WriteFile(stop, nil, 0o644)
		pids, _ := os.ReadFile(filepath.Join(sd, "pids"))
		for _, pid := range strings.Fields(string(pids)) {
			ack := filepath.Join(sd, "ack."+pid)
			for i := 0; i < 50; i++ {
				if _, err := os.Stat(ack); err == nil {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if _, err := os.Stat(ack); err != nil {
				t.Errorf("the stand-in git %s did not exit within 5s of the stop file", pid)
			}
		}
	})
	// The stand-in must be the git a lookup finds, or the real one would run.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if p, err := exec.LookPath("git"); err != nil || p != filepath.Join(bin, "git") {
		t.Fatalf("git resolves to %q (%v), not the stand-in: refusing to run the real git", p, err)
	}
	const timeout = 2 * time.Second
	start := time.Now()
	out, err := runInstallTest(timeout)
	if err == nil {
		t.Fatalf("a hung git: the run ended with no error\n%s", out)
	}
	if el := time.Since(start); el < timeout || el > 10*timeout {
		t.Errorf("a hung git: the run ended after %s, want about the deadline %s: %v\n%s", el, timeout, err, out)
	}
	if !strings.Contains(err.Error(), "still running after 2s") {
		t.Errorf("a hung git: the error does not name the deadline: %v", err)
	}
}

// runResult is what running the action's steps locally produced.
type runResult struct {
	artifactDir string
	summary     string
	exit        map[string]int // step name -> exit status (run steps only)
	outputs     map[string]map[string]string
}

// runAction executes the run steps of action.yml in order, as the Actions
// runner would for a composite action: `${{ inputs.X }}`, github.action_path
// and steps.ID.outputs.K are substituted, each step gets its own
// GITHUB_OUTPUT, GITHUB_PATH additions carry to later steps, a step without
// `if: always()` is skipped after a failure. uses: steps (setup-go, upload)
// are skipped: the local Go toolchain stands in for setup-go.
func runAction(t *testing.T, a *actionFile, in map[string]string, workspace string) *runResult {
	t.Helper()
	actionDir, _ := filepath.Abs(".")
	scratch := t.TempDir()
	runnerTemp := filepath.Join(scratch, "runner-temp")
	if err := os.MkdirAll(runnerTemp, 0o755); err != nil {
		t.Fatal(err)
	}
	summary := filepath.Join(scratch, "step-summary.md")
	pathFile := filepath.Join(scratch, "path")
	if err := os.WriteFile(summary, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	res := &runResult{exit: map[string]int{}, outputs: map[string]map[string]string{}}
	subst := func(s string) string {
		return exprRE.ReplaceAllStringFunc(s, func(m string) string {
			e := exprRE.FindStringSubmatch(m)[1]
			switch {
			case e == "github.action_path":
				return actionDir
			case strings.HasPrefix(e, "inputs."):
				name := strings.TrimPrefix(e, "inputs.")
				if v, ok := in[name]; ok {
					return v
				}
				d, ok := a.Inputs[name]
				if !ok {
					t.Fatalf("expression %q: no such input", e)
				}
				if d.Default == nil {
					return ""
				}
				return *d.Default
			case strings.HasPrefix(e, "steps."):
				p := strings.Split(e, ".")
				if len(p) != 4 || p[2] != "outputs" {
					t.Fatalf("unsupported expression %q", e)
				}
				return res.outputs[p[1]][p[3]]
			}
			t.Fatalf("unsupported expression %q", m)
			return ""
		})
	}

	var failed bool
	for i, s := range a.Runs.Steps {
		if s.Run == "" {
			continue // uses: steps are not run locally
		}
		switch strings.TrimSpace(s.If) {
		case "":
			if failed {
				continue
			}
		case "always()":
		default:
			t.Fatalf("step %q: unsupported if %q", s.Name, s.If)
		}
		outFile := filepath.Join(scratch, fmt.Sprintf("output-%d", i))
		if err := os.WriteFile(outFile, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		pb, _ := os.ReadFile(pathFile)
		env := append(os.Environ(),
			"CI=true",
			"GITHUB_ACTIONS=true",
			"GITHUB_WORKSPACE="+workspace,
			"GITHUB_ACTION_PATH="+actionDir,
			"RUNNER_TEMP="+runnerTemp,
			"GITHUB_OUTPUT="+outFile,
			"GITHUB_PATH="+pathFile,
			"GITHUB_STEP_SUMMARY="+summary,
		)
		for _, d := range strings.Fields(string(pb)) {
			env = append(env, "PATH="+d+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
		for k, v := range s.Env {
			env = append(env, k+"="+subst(v))
		}
		cmd := exec.Command("bash", "-eo", "pipefail", "-c", subst(s.Run))
		cmd.Dir = workspace
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			ee, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatalf("step %q: %v", s.Name, err)
			}
			code = ee.ExitCode()
			failed = true
		}
		res.exit[s.Name] = code
		t.Logf("step %q: exit %d\n%s", s.Name, code, tail(string(out), 40))
		ob, _ := os.ReadFile(outFile)
		if s.ID != "" {
			m := map[string]string{}
			for _, l := range strings.Split(string(ob), "\n") {
				if k, v, ok := strings.Cut(l, "="); ok {
					m[k] = v
				}
			}
			res.outputs[s.ID] = m
		}
	}
	sb, _ := os.ReadFile(summary)
	res.summary = string(sb)
	res.artifactDir = res.outputs["collect"]["artifact-dir"]
	return res
}

func tail(s string, n int) string {
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

const enforceStep = "Apply the exit policy"

// examplePkg returns the import path of the example package the action
// runs on (exec keeps its build under mangosim-out/exec/<import path>): the
// module path read from modRoot's go.mod plus /examples/flaky, so no module
// name is spelled here.
func examplePkg(t *testing.T, modRoot string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(modRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			return strings.Trim(f[1], `"`) + "/examples/flaky"
		}
	}
	t.Fatalf("%s/go.mod has no module line", modRoot)
	return ""
}

// skipUnlessLocalRun returns the workspace (the checkout holding the
// module), the example's working directory relative to it (read from the
// checkout, never spelled: the module's directory may have any name) and
// the module root.
func skipUnlessLocalRun(t *testing.T) (workspace, workdir, modRoot string) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds mangosim and runs 150 seeds; skipped with -short")
	}
	for _, tool := range []string{"bash", "jq", "tar", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	// The module root is action/..; the workspace is the checkout above it.
	modRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Dir(modRoot)
	workdir = filepath.Join(filepath.Base(modRoot), "examples", "flaky")
	if _, err := os.Stat(filepath.Join(ws, workdir, "flaky_test.go")); err != nil {
		t.Skipf("no %s under %s", workdir, ws)
	}
	return ws, workdir, modRoot
}

// TestActionRunsLocally runs the action's shell steps against examples/flaky
// with the GitHub variables faked: TestFetch fails on seeds 91, 106, 131 and others of
// 1:150, TestAnswer never.
func TestActionRunsLocally(t *testing.T) {
	ws, workdir, modRoot := skipUnlessLocalRun(t)
	a := load(t)
	pkg := examplePkg(t, modRoot)
	t.Cleanup(func() { os.RemoveAll(filepath.Join(modRoot, "mangosim-out", "exec", filepath.FromSlash(pkg))) })

	in := map[string]string{"working-directory": workdir, "seeds": "1:150"}
	r := runAction(t, a, in, ws)

	// The default policy fails the job on a flaky test, after everything
	// else has run.
	if got := r.exit[enforceStep]; got != 1 {
		t.Errorf("default policy: %q exit = %d, want 1", enforceStep, got)
	}
	if got := r.outputs["collect"]["failed"]; got != "true" {
		t.Errorf("failed output = %q, want true", got)
	}
	for name, c := range r.exit {
		if name != enforceStep && c != 0 {
			t.Errorf("step %q exit = %d, want 0 (only the policy step fails the job)", name, c)
		}
	}

	// Artefacts.
	var reports []struct {
		Package string `json:"package"`
		Seeds   string `json:"seeds"`
		Tests   []struct {
			Name    string   `json:"name"`
			Rollup  string   `json:"rollup"`
			Failing []uint64 `json:"failing_seeds"`
			Replay  string   `json:"replay"`
		} `json:"tests"`
	}
	rb, err := os.ReadFile(filepath.Join(r.artifactDir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rb, &reports); err != nil {
		t.Fatalf("report.json: %v", err)
	}
	if len(reports) != 1 || reports[0].Package != pkg || reports[0].Seeds != "1:150" {
		t.Fatalf("report.json = %s", rb)
	}
	rollups := map[string]string{}
	for _, tt := range reports[0].Tests {
		rollups[tt.Name] = tt.Rollup
	}
	if rollups["TestFetch"] != "flaky" || rollups["TestAnswer"] != "stable-pass" {
		t.Errorf("rollups = %v, want TestFetch flaky and TestAnswer stable-pass", rollups)
	}
	md := readFile(t, filepath.Join(r.artifactDir, "report.md"))
	if !strings.Contains(md, "| TestFetch | flaky |") {
		t.Errorf("report.md has no TestFetch row:\n%s", md)
	}
	repro := readFile(t, filepath.Join(r.artifactDir, "REPRO.md"))
	for _, want := range []string{"TestFetch (flaky)", "failing seeds: 91 106 131", "mangosim replay ", "/TestFetch/91/trace.txt"} {
		if !strings.Contains(repro, want) {
			t.Errorf("REPRO.md lacks %q:\n%s", want, repro)
		}
	}
	if strings.Contains(repro, "TestAnswer") {
		t.Errorf("REPRO.md lists a passing test:\n%s", repro)
	}
	var traces int
	filepath.WalkDir(r.artifactDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "trace.txt" {
			traces++
		}
		if err == nil && strings.HasSuffix(d.Name(), ".wasm") {
			t.Errorf("artefact holds a wasm module: %s", p)
		}
		return nil
	})
	var failing int
	for _, tt := range reports[0].Tests {
		failing += len(tt.Failing)
	}
	if failing < 3 || traces != failing {
		t.Errorf("artefact has %d trace.txt files for %d failing seeds, want one each and at least 3", traces, failing)
	}
	if _, err := os.Stat(filepath.Join(r.artifactDir, "test.log")); err != nil {
		t.Error(err)
	}

	// Step summary.
	if !strings.Contains(r.summary, "## mangosim exec") || !strings.Contains(r.summary, "**Failed:**") || !strings.Contains(r.summary, "| TestFetch | flaky |") {
		t.Errorf("step summary lacks the report:\n%s", r.summary)
	}
}

// TestActionExitPolicy runs the action with other fail-on values: the same
// run is a pass when the policy does not name flaky, a fail through the
// flaky-under-sim alias, and a configuration error for an unknown rollup.
func TestActionExitPolicy(t *testing.T) {
	ws, workdir, modRoot := skipUnlessLocalRun(t)
	a := load(t)
	pkg := examplePkg(t, modRoot)
	t.Cleanup(func() { os.RemoveAll(filepath.Join(modRoot, "mangosim-out", "exec", filepath.FromSlash(pkg))) })

	cases := []struct {
		failOn   string
		wantExit int
	}{
		{"stable-fail,timeout", 0},
		{"flaky-under-sim", 1},
		{"stable-fail,nonsense", 1},
	}
	for _, c := range cases {
		t.Run(c.failOn, func(t *testing.T) {
			in := map[string]string{"working-directory": workdir, "seeds": "1:150", "fail-on": c.failOn}
			r := runAction(t, a, in, ws)
			if got := r.exit[enforceStep]; got != c.wantExit {
				t.Errorf("fail-on %q: %q exit = %d, want %d (reason %q)", c.failOn, enforceStep, got, c.wantExit, r.outputs["collect"]["reason"])
			}
			// The artefacts are collected whatever the policy says.
			if _, err := os.Stat(filepath.Join(r.artifactDir, "REPRO.md")); err != nil {
				t.Error(err)
			}
		})
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// rollupsOf parses the per-test roll-up names out of cmd/mangosim's class
// registry source (exec_classify.go): the one list the runner itself keeps
// honest through its TestClassesExhaustive (every class reaches a roll-up).
// The action cannot import that package (it is package main), so the source
// is read as text; a roll-up renamed or added there moves this test with it.
func rollupsOf(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "cmd", "mangosim", "exec_classify.go"))
	if err != nil {
		t.Skipf("no cmd/mangosim source beside the action: %v", err)
	}
	var rollups []string
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`roll\w+\s+=\s+"([a-z-]+)"`).FindAllStringSubmatch(string(b), -1) {
		if !seen[m[1]] {
			rollups, seen[m[1]] = append(rollups, m[1]), true
		}
	}
	if len(rollups) < 8 {
		t.Fatalf("parsed only %d roll-up names from exec_classify.go (%v); the parser rotted", len(rollups), rollups)
	}
	return rollups
}

// TestCollectKnowsEveryRollup keeps the action's hand-kept roll-up lists in
// step with mangosim exec's: collect.sh's fail-on list must accept every roll-up
// and its always-fatal list must know every roll-up but internal (internal
// has its own always-fatal branch), and action.yml's fail-on description and
// the README must offer every roll-up a user can name. The lists are derived
// from the registry source, so the next class cannot land without the action
// learning it (review r1 BLOCKING 3: watchdog missed all three).
func TestCollectKnowsEveryRollup(t *testing.T) {
	rollups := rollupsOf(t)

	sh := readFile(t, "collect.sh")
	in := regexp.MustCompile(`IN\(([^)]*)\)`).FindStringSubmatch(sh)
	if in == nil {
		t.Fatal("collect.sh: no IN(...) fail-on list")
	}
	failOn := qwords(t, in[1])
	alwaysM := regexp.MustCompile(`\["stable-pass"[^\]]*\]`).FindStringSubmatch(sh)
	if alwaysM == nil {
		t.Fatal("collect.sh: no [\"stable-pass\"...] always-fatal list")
	}
	always := qwords(t, alwaysM[0])

	want := map[string]bool{internalRollup: true}
	for _, r := range rollups {
		want[r] = true
	}
	delete(want, "stable-pass") // nonsense as a fail-on choice
	if !equalSets(failOn, want) {
		t.Errorf("collect.sh fail-on list = %v, want every roll-up except stable-pass: %v", failOn, keys(want))
	}
	wantAlways := map[string]bool{}
	for r := range want {
		wantAlways[r] = true
	}
	wantAlways["stable-pass"] = true // a pass is known too
	delete(wantAlways, internalRollup)
	if !equalSets(always, wantAlways) {
		t.Errorf("collect.sh always-fatal list = %v, want every roll-up (stable-pass included, internal excluded): %v", always, keys(wantAlways))
	}

	// The docs offer every nameable roll-up. action.yml may name it anywhere;
	// the README must name it in the Exit policy's list sentence ("The
	// rollups are ..."), the sentence a user reads to pick a fail-on value:
	// a roll-up named only in passing prose elsewhere must fail, and so must
	// one dropped from the list.
	yml := readFile(t, "action.yml")
	readme := readFile(t, "README.md")
	list := regexp.MustCompile(`The rollups are [^.]*\.`).FindString(readme)
	if list == "" {
		t.Fatal(`README.md: no "The rollups are ..." list sentence in the Exit policy`)
	}
	for _, r := range rollups {
		if r == "stable-pass" {
			continue
		}
		if !strings.Contains(yml, r) {
			t.Errorf("action.yml does not name the roll-up %q", r)
		}
		if r == internalRollup {
			continue // always fatal, so not a nameable fail-on value; checked below
		}
		if !strings.Contains(list, "`"+r+"`") {
			t.Errorf("README.md's roll-up list does not name %q:\n%s", r, list)
		}
	}
	if !strings.Contains(readme, "`"+internalRollup+"`") {
		t.Errorf("README.md does not name the always-fatal roll-up %q", internalRollup)
	}
}

const internalRollup = "internal"

func qwords(t *testing.T, s string) map[string]bool {
	t.Helper()
	m := map[string]bool{}
	for _, w := range regexp.MustCompile(`"([a-z-]+)"`).FindAllStringSubmatch(s, -1) {
		m[w[1]] = true
	}
	return m
}

func equalSets(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func keys(m map[string]bool) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// fakeRun is a collect.sh input: the packages' reports, the go test log and
// status, and the fail-on value.
type fakeRun struct {
	failOn  string
	rc      string // "" leaves RUN_RC unset
	log     string
	reports map[string][]string // package -> rollups of its tests
}

type collected struct {
	failed, reason string
	raw            string // GITHUB_OUTPUT as written
}

// parseOutput reads a GITHUB_OUTPUT file as the runner does: name=value lines
// and name<<DELIM blocks, the last value of a name wins.
func parseOutput(raw string) map[string]string {
	m := map[string]string{}
	lines := strings.Split(raw, "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if k, d, ok := strings.Cut(l, "<<"); ok && !strings.Contains(k, "=") {
			var body []string
			for i++; i < len(lines) && lines[i] != d; i++ {
				body = append(body, lines[i])
			}
			m[k] = strings.Join(body, "\n")
		} else if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

// runCollect runs collect.sh alone on a fake runner temp dir.
func runCollect(t *testing.T, f fakeRun) collected {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	script, _ := filepath.Abs("collect.sh")
	dir := t.TempDir()
	rt := filepath.Join(dir, "rt")
	modroot := filepath.Join(dir, "mod")
	tmp := filepath.Join(rt, "mangosim-action")
	for _, d := range []string{tmp, filepath.Join(modroot, "mangosim-out", "exec")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	start := filepath.Join(tmp, "start")
	old := time.Now().Add(-time.Hour)
	if err := os.WriteFile(start, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(start, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "test.log"), []byte(f.log), 0o644); err != nil {
		t.Fatal(err)
	}
	for pkg, rollups := range f.reports {
		rd := filepath.Join(modroot, "mangosim-out", "exec", pkg)
		if err := os.MkdirAll(rd, 0o755); err != nil {
			t.Fatal(err)
		}
		type test struct {
			Name   string `json:"name"`
			Rollup string `json:"rollup"`
		}
		rep := struct {
			Package string `json:"package"`
			Tests   []test `json:"tests"`
		}{Package: pkg}
		for i, r := range rollups {
			rep.Tests = append(rep.Tests, test{Name: fmt.Sprintf("Test%d", i), Rollup: r})
		}
		b, _ := json.Marshal(rep)
		if err := os.WriteFile(filepath.Join(rd, "report.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rd, "report.md"), []byte("| fake |\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "output")
	if err := os.WriteFile(out, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script)
	cmd.Env = append(os.Environ(), "RUNNER_TEMP="+rt, "RUN_MODROOT="+modroot, "GITHUB_OUTPUT="+out,
		"GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"), "INPUT_FAIL_ON="+f.failOn)
	if f.rc != "" {
		cmd.Env = append(cmd.Env, "RUN_RC="+f.rc)
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("collect.sh: %v\n%s", err, b)
	}
	raw, _ := os.ReadFile(out)
	m := parseOutput(string(raw))
	return collected{failed: m["failed"], reason: m["reason"], raw: string(raw)}
}

// TestCollectNamesAlwaysFatalRollups checks the reason says why the job
// failed when the rollup is internal or unknown.
func TestCollectNamesAlwaysFatalRollups(t *testing.T) {
	failA := "FAIL\tm/a\t1.0s\nFAIL\n"
	for _, c := range []struct{ rollup, want string }{
		{"internal", "internal"},
		{"brand-new", "unknown rollup brand-new"},
	} {
		got := runCollect(t, fakeRun{failOn: "stable-fail,flaky,inconclusive", rc: "1", log: failA, reports: map[string][]string{"m/a": {c.rollup}}})
		if got.failed != "true" || !strings.Contains(got.reason, c.want) {
			t.Errorf("rollup %q: failed=%q reason=%q, want failed=true naming %q", c.rollup, got.failed, got.reason, c.want)
		}
	}
}

// TestCollectFailsClosed feeds collect.sh fake reports: every case below was
// once a way for a stable failure or a runner error to leave the job green.
func TestCollectFailsClosed(t *testing.T) {
	const def = "stable-fail,flaky"
	failA := "FAIL\tm/a\t1.0s\nFAIL\n"
	sf := map[string][]string{"m/a": {"stable-fail"}}
	cases := []struct {
		name       string
		run        fakeRun
		wantFailed string
	}{
		{"control: clean run passes", fakeRun{failOn: def, rc: "0", log: "ok\tm/a\t1.0s\n", reports: map[string][]string{"m/a": {"stable-pass"}}}, "false"},
		{"control: out-of-policy rollup passes", fakeRun{failOn: def, rc: "1", log: failA, reports: map[string][]string{"m/a": {"timeout"}}}, "false"},
		// watchdog is a known roll-up: not always fatal, and it fails the job
		// only when fail-on names it.
		{"control: watchdog rollup passes by default", fakeRun{failOn: def, rc: "1", log: failA, reports: map[string][]string{"m/a": {"watchdog"}}}, "false"},
		{"watchdog named in fail-on fails", fakeRun{failOn: "watchdog", rc: "1", log: failA, reports: map[string][]string{"m/a": {"watchdog"}}}, "true"},
		{"control: stable-fail fails", fakeRun{failOn: def, rc: "1", log: failA, reports: sf}, "true"},
		// An empty policy is a configuration error.
		{"empty policy: comma", fakeRun{failOn: ",", rc: "1", log: failA, reports: sf}, "true"},
		{"empty policy: blank", fakeRun{failOn: " ", rc: "1", log: failA, reports: sf}, "true"},
		{"empty policy: separators", fakeRun{failOn: ",,  ,", rc: "1", log: failA, reports: sf}, "true"},
		{"whitespace inside a token", fakeRun{failOn: "stable-fail flaky", rc: "1", log: failA, reports: sf}, "true"},
		// Input must not reach GITHUB_OUTPUT raw.
		{"newline injection", fakeRun{failOn: "stable-fail\nfailed=false", rc: "1", log: failA, reports: sf}, "true"},
		{"newline injection after unknown name", fakeRun{failOn: "nonsense\nfailed=false\n", rc: "1", log: failA, reports: sf}, "true"},
		{"heredoc delimiter injection", fakeRun{failOn: "x\nMANGOSIM_EOF\nfailed=false", rc: "1", log: failA, reports: sf}, "true"},
		// A runner error in one package is fatal whatever the others did.
		{"package b crashed without a report", fakeRun{failOn: def, rc: "1", log: "FAIL\tm/a\t1.0s\nFAIL\tm/b\t0.3s\nFAIL\n", reports: map[string][]string{"m/a": {"timeout"}}}, "true"},
		{"package b build failure beside a clean a", fakeRun{failOn: def, rc: "1", log: "ok\tm/a\t1.0s\nFAIL\tm/b [build failed]\nFAIL\n", reports: map[string][]string{"m/a": {"stable-pass"}}}, "true"},
		{"package b has only a passing report", fakeRun{failOn: def, rc: "1", log: "FAIL\tm/a\t1.0s\nFAIL\tm/b\t1.0s\n", reports: map[string][]string{"m/a": {"unsupported"}, "m/b": {"stable-pass"}}}, "true"},
		{"control: both packages report an excluded outcome", fakeRun{failOn: def, rc: "1", log: "FAIL\tm/a\t1.0s\nFAIL\tm/b\t1.0s\n", reports: map[string][]string{"m/a": {"timeout"}, "m/b": {"inconclusive"}}}, "false"},
		// internal (a failure of mangosim) and a rollup the action does not know
		// fail the job whatever fail-on says.
		{"internal, default fail-on", fakeRun{failOn: def, rc: "1", log: failA, reports: map[string][]string{"m/a": {"internal"}}}, "true"},
		{"internal, stable-fail,flaky,inconclusive", fakeRun{failOn: "stable-fail,flaky,inconclusive", rc: "1", log: failA, reports: map[string][]string{"m/a": {"internal"}}}, "true"},
		{"internal, listed in fail-on", fakeRun{failOn: "stable-fail,internal", rc: "1", log: failA, reports: map[string][]string{"m/a": {"internal"}}}, "true"},
		{"internal beside a passing package", fakeRun{failOn: def, rc: "1", log: failA, reports: map[string][]string{"m/a": {"internal"}, "m/b": {"stable-pass"}}}, "true"},
		{"unknown rollup, default fail-on", fakeRun{failOn: def, rc: "1", log: failA, reports: map[string][]string{"m/a": {"brand-new"}}}, "true"},
		{"unknown rollup, stable-fail,flaky,inconclusive", fakeRun{failOn: "stable-fail,flaky,inconclusive", rc: "1", log: failA, reports: map[string][]string{"m/a": {"brand-new"}}}, "true"},
		{"unknown rollup with a clean log", fakeRun{failOn: def, rc: "0", log: "ok\tm/a\t1.0s\n", reports: map[string][]string{"m/a": {"stable-pass", "brand-new"}}}, "true"},
		// A non-zero status with nothing to attribute it to, or no status.
		{"nonzero status, no FAIL line", fakeRun{failOn: def, rc: "2", log: "boom\n", reports: map[string][]string{"m/a": {"timeout"}}}, "true"},
		{"missing status", fakeRun{failOn: def, log: "ok\tm/a\t1.0s\n", reports: map[string][]string{"m/a": {"stable-pass"}}}, "true"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runCollect(t, c.run)
			if got.failed != c.wantFailed {
				t.Errorf("failed = %q, want %q (reason %q)\nGITHUB_OUTPUT:\n%s", got.failed, c.wantFailed, got.reason, got.raw)
			}
			// failed is written once, last, and only as true or false.
			lines := strings.Split(strings.TrimRight(got.raw, "\n"), "\n")
			if last := lines[len(lines)-1]; last != "failed=true" && last != "failed=false" {
				t.Errorf("last GITHUB_OUTPUT line = %q, want failed=true|false", last)
			}
			n := 0
			for _, l := range lines {
				if strings.HasPrefix(l, "failed=") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("GITHUB_OUTPUT has %d failed= lines, want 1:\n%s", n, got.raw)
			}
			if c.wantFailed == "true" && got.reason == "" {
				t.Error("a failed run gave no reason")
			}
		})
	}
}
