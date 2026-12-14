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
	"slices"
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
	for _, name := range []string{"packages", "seeds", "schedmode", "std", "faults", "race", "fail-on", "fault-fail"} {
		if _, ok := a.Inputs[name]; !ok {
			t.Errorf("missing input %q", name)
		}
	}
	if d := a.Inputs["race"].Default; d == nil || *d != "auto" {
		t.Errorf("race default = %v, want auto", d)
	}
	if d := a.Inputs["fail-on"].Default; d == nil || *d != "" {
		t.Errorf("fail-on default = %v, want empty string", d)
	}
	if d := a.Inputs["faults"].Default; d == nil || *d != "" {
		t.Errorf("faults default = %v, want empty string", d)
	}
	if d := a.Inputs["fault-fail"].Default; d == nil || *d != "true" {
		t.Errorf("fault-fail default = %v, want true", d)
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
	stepEnv := map[string]map[string]bool{}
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
			if stepEnv[m[1]] == nil {
				stepEnv[m[1]] = map[string]bool{}
			}
			for k := range s.Env {
				stepEnv[m[1]][k] = true
			}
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
		// Every INPUT_* variable a script reads is wired in that step's env,
		// and every INPUT_* wired in that step's env is read by the script.
		b, _ := os.ReadFile(sc)
		seen := map[string]bool{}
		for _, m := range regexp.MustCompile(`INPUT_[A-Z_]+`).FindAllString(string(b), -1) {
			seen[m] = true
			if !stepEnv[sc][m] {
				t.Errorf("script %s reads %s, which its step does not set in env", sc, m)
			}
		}
		for k := range stepEnv[sc] {
			if strings.HasPrefix(k, "INPUT_") && !seen[k] {
				t.Errorf("step running %s sets %s in env, which %s never reads", sc, k, sc)
			}
		}
	}

	// The native race step runs before eval "$(mangosim env)" sets GOOS=wasip1:
	// it must come after the mangosim install step and before the run step.
	raceAt, installAt, runAt := -1, -1, -1
	for i, s := range a.Runs.Steps {
		switch {
		case s.ID == "race":
			raceAt = i
		case s.ID == "run":
			runAt = i
		case strings.Contains(s.Run, "/install.sh"):
			installAt = i
		}
	}
	switch {
	case raceAt < 0:
		t.Error("action.yml has no step with id race")
	case installAt < 0:
		t.Error("action.yml has no step running install.sh")
	case runAt < 0:
		t.Error("action.yml has no step with id run")
	case !(installAt < raceAt && raceAt < runAt):
		t.Errorf("step id race is at %d, want after the install step (%d) and before the run step (%d)", raceAt, installAt, runAt)
	}

	// The collect step reads the race step's outputs, including the resolved
	// mode: it must not read INPUT_RACE and parse the input a second time.
	for _, s := range a.Runs.Steps {
		if s.ID != "collect" {
			continue
		}
		for _, k := range []string{"RACE_MODE", "RACE_STATUS", "RACE_RC", "RACE_PACKAGES"} {
			if _, ok := s.Env[k]; !ok {
				t.Errorf("collect step env has no %s", k)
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
			res.outputs[s.ID] = parseOutput(string(ob))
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
	for _, want := range []string{"TestFetch (flaky)", "failing seeds: 91 106 131", "mangosim replay ", "/TestFetch/91/trace.txt", "\nview:\n\n    mangosim view "} {
		if !strings.Contains(repro, want) {
			t.Errorf("REPRO.md lacks %q:\n%s", want, repro)
		}
	}
	// The view line names the trace of the seed whose replay is the test's:
	// seed 91, the first failing one.
	if i := strings.Index(repro, "\nview:\n\n    mangosim view "); i >= 0 {
		rest := repro[i+len("\nview:\n\n    mangosim view "):]
		if line := strings.SplitN(rest, "\n", 2)[0]; !strings.HasSuffix(line, "/TestFetch/91/trace.txt") {
			t.Errorf("view line = %q, want it to end in /TestFetch/91/trace.txt", line)
		}
	}
	// Its artefact twin names the trace where the downloaded artefact keeps
	// it: the same <artifact>/<package>/TestFetch/91/trace.txt path the replay
	// twin names, quoted because < and > are outside shellQuote's safe set.
	traceRel := filepath.ToSlash(filepath.Join(pkg, "TestFetch", "91", "trace.txt"))
	if _, err := os.Stat(filepath.Join(r.artifactDir, filepath.FromSlash(traceRel))); err != nil {
		t.Errorf("artefact trace: %v", err)
	}
	wantArtefactView := "mangosim view '<artifact>/" + traceRel + "'"
	lines := strings.Split(repro, "\n")
	artefactView := false
	for i, line := range lines {
		if line != "view from the downloaded artefact:" {
			continue
		}
		artefactView = true
		if i+2 >= len(lines) {
			t.Fatalf("REPRO.md ends before the artefact view command:\n%s", repro)
		}
		if got := strings.TrimPrefix(lines[i+2], "    "); got != wantArtefactView {
			t.Errorf("artefact view line = %q, want %q", got, wantArtefactView)
		}
	}
	if !artefactView {
		t.Errorf("REPRO.md lacks an artefact view command:\n%s", repro)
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

// TestCollectViewQuote pins the jq `q` def collect.sh uses to quote a view
// line's trace path: a path in shellQuote's safe set stays unquoted, and any
// other path goes through @sh. The def is read from collect.sh, so a change
// there fails this row.
func TestCollectViewQuote(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not found")
	}
	m := regexp.MustCompile(`(?m)^\s*(def q: .*)$`).FindStringSubmatch(readFile(t, "collect.sh"))
	if m == nil {
		t.Fatal("collect.sh has no `def q:` line")
	}
	for _, c := range []struct{ path, want string }{
		{"/a/b/trace.txt", "/a/b/trace.txt"},
		{"/a b/trace.txt", "'/a b/trace.txt'"},
	} {
		out, err := exec.Command("jq", "-nr", "--arg", "p", c.path, m[1]+" $p | q").Output()
		if err != nil {
			t.Fatalf("jq: %v", err)
		}
		if got := strings.TrimRight(string(out), "\n"); got != c.want {
			t.Errorf("q(%q) = %q, want %q", c.path, got, c.want)
		}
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
// status, the fail-on value and the optional fault-fail value.
type fakeRun struct {
	failOn    string              // INPUT_FAIL_ON; "" leaves it empty (default policy)
	faultFail *string             // INPUT_FAULT_FAIL; nil leaves it unset (defaults to true)
	rc        string              // RUN_RC; "" leaves RUN_RC unset
	log       string              // test.log contents
	reports   map[string][]string // package -> rollups of its tests
	// Race step inputs. A nil field takes the passing step's value: raceMode nil
	// means action.yml's default (auto), and status, rc and packages default to
	// pass, 0 and example.com/m/kv, so rows that do not set them keep their
	// meaning. raceMode is the race step's resolved mode output (RACE_MODE), not
	// the input: collect.sh must not read INPUT_RACE at all. inputRace, when
	// set, puts INPUT_RACE in the environment so a row can show collect.sh
	// ignores it.
	raceMode   *string // RACE_MODE
	raceStatus *string // RACE_STATUS
	raceRC     *string // RACE_RC
	racePkgs   *string // RACE_PACKAGES
	inputRace  *string // INPUT_RACE (must have no effect)
}

type collected struct {
	failed, reason string // collect step verdict outputs
	raw            string // GITHUB_OUTPUT as written
	summary        string // GITHUB_STEP_SUMMARY as written
	repro          string // REPRO.md as written
}

// strPtr returns a pointer to s, for optional fakeRun inputs.
func strPtr(s string) *string { return &s }

// envWithout returns os.Environ() with any entry naming one of drop removed.
func envWithout(drop ...string) []string {
	out := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		skip := false
		for _, d := range drop {
			if k == d {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

// defaultCollectRun returns a fakeRun populated with action.yml's declared
// defaults for fail-on and fault-fail.
func defaultCollectRun(t *testing.T, rc, log string, reports map[string][]string) fakeRun {
	t.Helper()
	a := load(t)
	fr := fakeRun{rc: rc, log: log, reports: reports}
	if in, ok := a.Inputs["fail-on"]; ok && in.Default != nil {
		fr.failOn = *in.Default
	}
	if in, ok := a.Inputs["fault-fail"]; ok && in.Default != nil {
		v := *in.Default
		fr.faultFail = &v
	}
	return fr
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
	summaryFile := filepath.Join(dir, "summary")
	// A nil raceMode field is the passing step's value, so rows that predate the
	// race step keep their meaning.
	raceMode := "auto"
	if d := load(t).Inputs["race"].Default; d != nil {
		raceMode = *d
	}
	if f.raceMode != nil {
		raceMode = *f.raceMode
	}
	raceStatus, raceRC, racePkgs := "pass", "0", "example.com/m/kv"
	if f.raceStatus != nil {
		raceStatus = *f.raceStatus
	}
	if f.raceRC != nil {
		raceRC = *f.raceRC
	}
	if f.racePkgs != nil {
		racePkgs = *f.racePkgs
	}
	cmd := exec.Command("bash", script)
	cmd.Env = append(envWithout("INPUT_FAIL_ON", "INPUT_FAULT_FAIL", "INPUT_RACE", "RUN_RC", "RUN_MODROOT", "RACE_MODE", "RACE_STATUS", "RACE_RC", "RACE_PACKAGES"),
		"RUNNER_TEMP="+rt, "RUN_MODROOT="+modroot, "GITHUB_OUTPUT="+out,
		"GITHUB_STEP_SUMMARY="+summaryFile, "INPUT_FAIL_ON="+f.failOn,
		"RACE_MODE="+raceMode, "RACE_STATUS="+raceStatus, "RACE_RC="+raceRC, "RACE_PACKAGES="+racePkgs)
	if f.faultFail != nil {
		cmd.Env = append(cmd.Env, "INPUT_FAULT_FAIL="+*f.faultFail)
	}
	if f.inputRace != nil {
		cmd.Env = append(cmd.Env, "INPUT_RACE="+*f.inputRace)
	}
	if f.rc != "" {
		cmd.Env = append(cmd.Env, "RUN_RC="+f.rc)
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("collect.sh: %v\n%s", err, b)
	}
	raw, _ := os.ReadFile(out)
	sum, _ := os.ReadFile(summaryFile)
	repro, _ := os.ReadFile(filepath.Join(rt, "mangosim-artifacts", "REPRO.md"))
	m := parseOutput(string(raw))
	return collected{failed: m["failed"], reason: m["reason"], raw: string(raw), summary: string(sum), repro: string(repro)}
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
	// def is action.yml's shipped fail-on default: empty since the fault-fail
	// change, meaning stable-fail,flaky plus fault-fail. Rows with it run the
	// real empty-default policy (including its fault-fail append), not an
	// explicit list; before review r1 they pinned the explicit
	// "stable-fail,flaky" while their names said "default".
	def := ""
	if d := load(t).Inputs["fail-on"].Default; d != nil {
		def = *d
	}
	failA := "FAIL\tm/a\t1.0s\nFAIL\n"
	okLog := "ok\tm/a\t1.0s\n"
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
		{"no reports, nonzero status", fakeRun{failOn: def, rc: "2", log: "boom\n", reports: nil}, "true"},
		{"missing status", fakeRun{failOn: def, log: okLog, reports: map[string][]string{"m/a": {"stable-pass"}}}, "true"},
		// One row per rollup under the shipped default (defaultCollectRun:
		// the empty fail-on and fault-fail exactly as action.yml declares
		// them), so the default's content is pinned by each rollup's verdict
		// and not only by the policy text inside the reason (review r1
		// BLOCKING 2: a mutant appending timeout to the default kept that
		// text). The control rows above cover stable-pass, stable-fail,
		// timeout, watchdog, internal and unknown under the same default.
		{"default: flaky fails", defaultCollectRun(t, "1", failA, map[string][]string{"m/a": {"flaky"}}), "true"},
		{"default: fault-fail fails", defaultCollectRun(t, "1", failA, map[string][]string{"m/a": {"fault-fail"}}), "true"},
		{"default: inconclusive passes", defaultCollectRun(t, "1", failA, map[string][]string{"m/a": {"inconclusive"}}), "false"},
		{"default: unsupported passes", defaultCollectRun(t, "1", failA, map[string][]string{"m/a": {"unsupported"}}), "false"},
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

// checkCollectOutput checks the GITHUB_OUTPUT invariants shared by every
// collect.sh test: failed is written once, last, as true or false, and a failed
// run always gives a non-empty reason.
func checkCollectOutput(t *testing.T, got collected, wantFailed string) {
	t.Helper()
	if got.failed != wantFailed {
		t.Errorf("failed = %q, want %q (reason %q)\nGITHUB_OUTPUT:\n%s", got.failed, wantFailed, got.reason, got.raw)
	}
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
	if wantFailed == "true" && got.reason == "" {
		t.Error("a failed run gave no reason")
	}
}

// TestCollectFaultFailPolicy covers the fail-on and fault-fail input matrix:
// default inputs fail on fault-fail, fault-fail: false passes it and says so in
// the summary, explicit fail-on with default fault-fail adds fault-fail,
// fault-fail: false together with fault-fail listed in fail-on fails closed
// naming both inputs, and unknown fault-fail or empty explicit fail-on values
// fail closed.
func TestCollectFaultFailPolicy(t *testing.T) {
	failA := "FAIL\tm/a\t1.0s\nFAIL\n"
	okLog := "ok\tm/a\t1.0s\n"
	ff := map[string][]string{"m/a": {"fault-fail"}}
	sf := map[string][]string{"m/a": {"stable-fail"}}
	fl := map[string][]string{"m/a": {"flaky"}}
	clean := map[string][]string{"m/a": {"stable-pass"}}

	const ffNote = "`fault-fail` results did not fail the job"

	cases := []struct {
		name          string
		run           fakeRun
		wantFailed    string
		wantReason    []string
		wantSummary   []string
		forbidSummary []string
	}{
		{
			name:          "default inputs from action.yml fail on fault-fail",
			run:           defaultCollectRun(t, "1", failA, ff),
			wantFailed:    "true",
			wantReason:    []string{"stable-fail,flaky,fault-fail", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "default inputs (empty fail-on, unset fault-fail) fail on fault-fail",
			run:           fakeRun{failOn: "", rc: "1", log: failA, reports: ff},
			wantFailed:    "true",
			wantReason:    []string{"stable-fail,flaky,fault-fail", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "default inputs pass clean run without fault-fail note",
			run:           defaultCollectRun(t, "0", okLog, clean),
			wantFailed:    "false",
			wantSummary:   []string{"**Passed**", "stable-fail,flaky,fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:        "fault-fail false with default fail-on passes fault-fail and notes it",
			run:         fakeRun{failOn: "", faultFail: strPtr("false"), rc: "1", log: failA, reports: ff},
			wantFailed:  "false",
			wantSummary: []string{"**Passed**", "stable-fail,flaky", "fault-fail: false", ffNote},
		},
		{
			name:       "fault-fail false with default fail-on still fails on stable-fail",
			run:        fakeRun{failOn: "", faultFail: strPtr("false"), rc: "1", log: failA, reports: sf},
			wantFailed: "true",
			wantReason: []string{"stable-fail"},
		},
		{
			name:       "fault-fail false with default fail-on still fails on flaky",
			run:        fakeRun{failOn: "", faultFail: strPtr("false"), rc: "1", log: failA, reports: fl},
			wantFailed: "true",
			wantReason: []string{"flaky"},
		},
		{
			name:          "explicit fail-on stable-fail with fault-fail true fails on fault-fail",
			run:           fakeRun{failOn: "stable-fail", faultFail: strPtr("true"), rc: "1", log: failA, reports: ff},
			wantFailed:    "true",
			wantReason:    []string{"exit policy (stable-fail,fault-fail):", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "explicit fail-on stable-fail with unset fault-fail fails on fault-fail",
			run:           fakeRun{failOn: "stable-fail", rc: "1", log: failA, reports: ff},
			wantFailed:    "true",
			wantReason:    []string{"exit policy (stable-fail,fault-fail):", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "explicit fail-on stable-fail with fault-fail true keeps flaky out of policy",
			run:           fakeRun{failOn: "stable-fail", faultFail: strPtr("true"), rc: "1", log: failA, reports: fl},
			wantFailed:    "false",
			wantSummary:   []string{"**Passed**", "stable-fail,fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "explicit fail-on listing fault-fail with fault-fail true does not duplicate token",
			run:           fakeRun{failOn: "stable-fail,fault-fail", faultFail: strPtr("true"), rc: "1", log: failA, reports: ff},
			wantFailed:    "true",
			wantReason:    []string{"exit policy (stable-fail,fault-fail):"},
			forbidSummary: []string{ffNote},
		},
		{
			name:        "explicit fail-on stable-fail with fault-fail false passes fault-fail and notes it",
			run:         fakeRun{failOn: "stable-fail", faultFail: strPtr("false"), rc: "1", log: failA, reports: ff},
			wantFailed:  "false",
			wantSummary: []string{"**Passed**", "exit policy (stable-fail)", ffNote},
		},
		{
			name:          "conflict: fault-fail false with fail-on listing fault-fail fails closed on fault-fail report",
			run:           fakeRun{failOn: "stable-fail,fault-fail", faultFail: strPtr("false"), rc: "1", log: failA, reports: ff},
			wantFailed:    "true",
			wantReason:    []string{"fail-on", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "conflict: fault-fail false with fail-on listing fault-fail fails closed on clean report",
			run:           fakeRun{failOn: "stable-fail,fault-fail", faultFail: strPtr("false"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fail-on", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "conflict: fault-fail false with fail-on only fault-fail fails closed on clean report",
			run:           fakeRun{failOn: "fault-fail", faultFail: strPtr("false"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fail-on", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "conflict: fault-fail false with padded fault-fail token fails closed",
			run:           fakeRun{failOn: " stable-fail , fault-fail ", faultFail: strPtr("false"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fail-on", "fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "unknown fault-fail: yes fails closed",
			run:           fakeRun{failOn: "", faultFail: strPtr("yes"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail", "yes"},
			forbidSummary: []string{ffNote}, // an invalid value is not "fault-fail: false is set"
		},
		{
			name:          "unknown fault-fail: 1 fails closed",
			run:           fakeRun{failOn: "", faultFail: strPtr("1"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "unknown fault-fail: TRUE wrong case fails closed",
			run:           fakeRun{failOn: "", faultFail: strPtr("TRUE"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "unknown fault-fail: explicit empty string fails closed",
			run:           fakeRun{failOn: "", faultFail: strPtr(""), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "unknown fault-fail: padded true fails closed",
			run:           fakeRun{failOn: "", faultFail: strPtr(" true "), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "unknown fault-fail: newline injection fails closed safely",
			run:           fakeRun{failOn: "", faultFail: strPtr("true\nfailed=false"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail"},
			forbidSummary: []string{ffNote},
		},
		{
			name:          "unknown fault-fail with explicit fail-on fails closed",
			run:           fakeRun{failOn: "stable-fail", faultFail: strPtr("bogus"), rc: "0", log: okLog, reports: clean},
			wantFailed:    "true",
			wantReason:    []string{"fault-fail", "bogus"},
			forbidSummary: []string{ffNote},
		},
		{
			name:       "empty explicit fail-on comma with fault-fail true fails closed on clean report",
			run:        fakeRun{failOn: ",", faultFail: strPtr("true"), rc: "0", log: okLog, reports: clean},
			wantFailed: "true",
			wantReason: []string{"empty after parsing"},
		},
		{
			name:       "empty explicit fail-on space with fault-fail false fails closed on clean report",
			run:        fakeRun{failOn: " ", faultFail: strPtr("false"), rc: "0", log: okLog, reports: clean},
			wantFailed: "true",
			wantReason: []string{"empty after parsing"},
		},
		{
			name:       "unknown rollup in fail-on with fault-fail true fails closed on clean report",
			run:        fakeRun{failOn: "stable-fail,nonsense", faultFail: strPtr("true"), rc: "0", log: okLog, reports: clean},
			wantFailed: "true",
			wantReason: []string{"unknown rollup", "nonsense"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runCollect(t, c.run)
			checkCollectOutput(t, got, c.wantFailed)
			for _, w := range c.wantReason {
				if !strings.Contains(got.reason, w) {
					t.Errorf("reason = %q, want substring %q", got.reason, w)
				}
			}
			for _, w := range c.wantSummary {
				if !strings.Contains(got.summary, w) {
					t.Errorf("summary lacks %q:\n%s", w, got.summary)
				}
			}
			for _, b := range c.forbidSummary {
				if strings.Contains(got.summary, b) {
					t.Errorf("summary unexpectedly contains %q:\n%s", b, got.summary)
				}
			}
		})
	}
}

// permsOf appends to out every ordered list of n distinct values of vals,
// every order, so a mutant that keeps only one position of the list (first
// only, last only) is caught whichever rollup it drops.
func permsOf(out *[][]string, cur, vals []string, n int) {
	if len(cur) == n {
		*out = append(*out, append([]string(nil), cur...))
		return
	}
	for i, v := range vals {
		rest := append([]string(nil), vals[:i]...)
		rest = append(rest, vals[i+1:]...)
		next := append(append([]string(nil), cur...), v)
		permsOf(out, next, rest, n)
	}
}

// TestCollectExplicitPolicyMatrix pins the explicit fail-on policy as a
// property table: every ordered list of one to three rollups (every order,
// from a four-rollup universe: stable-fail, flaky, watchdog, fault-fail —
// one plain member, the alias target, the roll-up a past review found
// missing, and the conditional token), with fault-fail true, false and, for
// the one-rollup lists, unset, against every report rollup; each case
// asserts the exact pass/fail. Under the default fault-fail the effective
// policy is the list plus fault-fail, so every rollup of the effective
// policy gets its own collect.sh run expecting the job to fail (a mutant
// that drops a token is named by that token's own failing case) and the
// reason must name the whole effective policy; every other known rollup
// must pass (one combined report; the reason names any rollup that did
// hit); internal and an unknown rollup fail whatever the policy says; and
// fault-fail: false with fault-fail listed fails closed on every report
// rollup. Review r1 BLOCKING 1: the append of fault-fail to an explicit
// list had a surviving first-only mutant ('.[:1] + ["fault-fail"]'), green
// on fail-on: stable-fail,flaky with a flaky test. The membership logic is
// uniform across roll-up names (one jq index over the parsed list; only the
// flaky-under-sim alias, covered by TestActionExitPolicy, and fault-fail's
// add-and-conflict handling, in the universe, treat a name specially), so
// permutations of this universe cover every code path and every position;
// TestCollectKnowsEveryRollup pins the name sets themselves.
func TestCollectExplicitPolicyMatrix(t *testing.T) {
	failA := "FAIL\tm/a\t1.0s\nFAIL\n"
	okLog := "ok\tm/a\t1.0s\n"
	universe := []string{"stable-fail", "flaky", "watchdog", "fault-fail"}
	known := []string{"stable-fail", "flaky", "fault-fail", "timeout", "watchdog", "inconclusive", "unsupported"}
	fatal := []string{"internal", "brand-new"}
	every := append(append([]string(nil), known...), "internal", "stable-pass", "brand-new")

	var lists [][]string
	for n := 1; n <= 3; n++ {
		permsOf(&lists, nil, universe, n)
	}
	ffTrue, ffFalse := strPtr("true"), strPtr("false")
	ffName := func(ff *string) string {
		switch {
		case ff == nil:
			return "unset"
		case *ff == "true":
			return "true"
		default:
			return "false"
		}
	}

	type matrixCase struct {
		list []string
		ff   *string
	}
	var cases []matrixCase
	for _, l := range lists {
		cases = append(cases, matrixCase{l, ffTrue}, matrixCase{l, ffFalse})
	}
	for _, l := range lists[:len(universe)] { // the one-rollup lists; unset takes fault-fail's default branch
		cases = append(cases, matrixCase{l, nil})
	}
	// Named lists over the rollups outside the permutation universe, so
	// their names go through the same paths.
	cases = append(cases,
		matrixCase{[]string{"timeout", "inconclusive", "unsupported"}, ffTrue},
		matrixCase{[]string{"unsupported", "timeout"}, ffFalse},
		matrixCase{[]string{"watchdog", "timeout", "inconclusive"}, nil},
	)

	for _, c := range cases {
		list := strings.Join(c.list, ",")
		t.Run(list+" ff="+ffName(c.ff), func(t *testing.T) {
			in := func(rc, log string, rollups []string) fakeRun {
				return fakeRun{failOn: list, faultFail: c.ff, rc: rc, log: log,
					reports: map[string][]string{"m/a": rollups}}
			}
			if c.ff != nil && *c.ff == "false" && slices.Contains(c.list, "fault-fail") {
				// The conflict fails closed before any report is read:
				// every report rollup fails the job, naming both inputs.
				for _, r := range every {
					got := runCollect(t, in("0", okLog, []string{r}))
					checkCollectOutput(t, got, "true")
					if !strings.Contains(got.reason, "conflicting inputs") {
						t.Errorf("report rollup %s: reason = %q, want the conflicting-inputs message", r, got.reason)
					}
				}
				return
			}
			policy := append([]string(nil), c.list...)
			if (c.ff == nil || *c.ff == "true") && !slices.Contains(policy, "fault-fail") {
				policy = append(policy, "fault-fail")
			}
			wantPolicy := "exit policy (" + strings.Join(policy, ",") + ")"
			for _, r := range policy {
				got := runCollect(t, in("1", failA, []string{r}))
				checkCollectOutput(t, got, "true")
				if !strings.Contains(got.reason, wantPolicy) || !strings.Contains(got.reason, "Test0 "+r) {
					t.Errorf("report rollup %s: reason = %q, want %q naming the rollup", r, got.reason, wantPolicy)
				}
			}
			var outs []string
			for _, r := range known {
				if !slices.Contains(policy, r) {
					outs = append(outs, r)
				}
			}
			got := runCollect(t, in("0", okLog, append(outs, "stable-pass")))
			checkCollectOutput(t, got, "false")
			for _, banned := range []string{"exit policy", "always fatal", "runner error"} {
				if strings.Contains(got.reason, banned) {
					t.Errorf("out-of-policy report %v: reason = %q, unexpectedly contains %q", outs, got.reason, banned)
				}
			}
			got = runCollect(t, in("0", okLog, fatal))
			checkCollectOutput(t, got, "true")
			if !strings.Contains(got.reason, "always fatal") {
				t.Errorf("always-fatal report: reason = %q, want the always-fatal message", got.reason)
			}
		})
	}
}

// formatMissingCapture formats the failure diagnostic when TestRunStepFaults's
// stand-in go never wrote its capture file, naming run.sh's exit code, stderr,
// stdout and GITHUB_OUTPUT.
func formatMissingCapture(capErr error, exitCode int, stderr, stdout, ghOut string) string {
	return fmt.Sprintf("capture file missing (%v); run.sh exit=%d\nstderr:\n%s\nstdout:\n%s\nGITHUB_OUTPUT:\n%s",
		capErr, exitCode, stderr, stdout, ghOut)
}

// TestRunStepFaults runs action.yml's run step offline (with stand-in go and
// mangosim first on PATH) and checks that inputs.faults exports MANGOSIM_FAULTS
// only when non-empty, passes an unknown profile through to go test whose
// non-zero exit is recorded in output rc, and passes -std to mangosim env only
// when std or schedmode is set.
func TestRunStepFaults(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	a := load(t)
	var runStep *step
	for i := range a.Runs.Steps {
		if a.Runs.Steps[i].ID == "run" {
			runStep = &a.Runs.Steps[i]
			break
		}
	}
	if runStep == nil {
		t.Fatal("action.yml has no step with id run")
	}
	actionDir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	fakeMangosim := filepath.Join(fakeBin, "mangosim")
	fakeGo := filepath.Join(fakeBin, "go")
	fakeMangosimBody := `#!/usr/bin/env bash
if [ -n "${FAKE_MANGOSIM_ARGS:-}" ]; then
  printf '%d' "$#" > "$FAKE_MANGOSIM_ARGS"
  for a in "$@"; do printf '|%s' "$a" >> "$FAKE_MANGOSIM_ARGS"; done
  printf '\n' >> "$FAKE_MANGOSIM_ARGS"
fi
printf 'export FAKE_MANGOSIM_ENV=1\n'
`
	if err := os.WriteFile(fakeMangosim, []byte(fakeMangosimBody), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGoBody := `#!/usr/bin/env bash
if [ "${1:-}" = env ] && [ "${2:-}" = GOMOD ]; then
  printf '%s/go.mod\n' "$PWD"
  exit 0
fi
if [ "${MANGOSIM_FAULTS+x}" = x ]; then
  printf 'SET=%s\n' "$MANGOSIM_FAULTS" > "${FAKE_CAPTURE:?}"
else
  printf 'UNSET\n' > "${FAKE_CAPTURE:?}"
fi
exit "${FAKE_GO_RC:-0}"
`
	if err := os.WriteFile(fakeGo, []byte(fakeGoBody), 0o755); err != nil {
		t.Fatal(err)
	}

	substInput := func(s string, in map[string]string) string {
		return exprRE.ReplaceAllStringFunc(s, func(m string) string {
			e := exprRE.FindStringSubmatch(m)[1]
			if e == "github.action_path" {
				return actionDir
			}
			if name, ok := strings.CutPrefix(e, "inputs."); ok {
				if v, ok := in[name]; ok {
					return v
				}
				d := a.Inputs[name].Default
				if d == nil {
					return ""
				}
				return *d
			}
			t.Fatalf("unsupported expression %q in run step", m)
			return ""
		})
	}

	cases := []struct {
		name        string            // subtest description
		in          map[string]string // workflow inputs to substitute
		fakeRC      string            // exit code the stand-in go returns
		wantCapture string            // expected MANGOSIM_FAULTS capture line
		wantOutRC   string            // expected rc written to GITHUB_OUTPUT
		wantEnvArgs string            // expected argc|arg... received by stand-in mangosim
	}{
		{"faults disk exported", map[string]string{"faults": "disk"}, "0", "SET=disk", "0", "1|env"},
		{"default empty faults exports nothing", map[string]string{}, "0", "UNSET", "0", "1|env"},
		{"explicit empty faults exports nothing", map[string]string{"faults": ""}, "0", "UNSET", "0", "1|env"},
		{"seeds set with empty faults exports no MANGOSIM_FAULTS", map[string]string{"seeds": "1:5"}, "0", "UNSET", "0", "1|env"},
		{"unknown faults reaches go test and records non-zero rc", map[string]string{"faults": "bogus"}, "1", "SET=bogus", "1", "1|env"},
		{"std set passes -std to mangosim env with faults", map[string]string{"std": "net", "faults": "disk"}, "0", "SET=disk", "0", "3|env|-std|net"},
		{"schedmode adds sched to default std", map[string]string{"schedmode": "random"}, "0", "UNSET", "0", "3|env|-std|fastpath,net,exec,syscall,sched"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			ws := filepath.Join(dir, "ws")
			rt := filepath.Join(dir, "rt")
			if err := os.MkdirAll(ws, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(rt, 0o755); err != nil {
				t.Fatal(err)
			}
			outFile := filepath.Join(dir, "output")
			if err := os.WriteFile(outFile, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			capFile := filepath.Join(dir, "capture")
			argsFile := filepath.Join(dir, "mangosim-args")

			// Guard: verify the stand-in go and mangosim resolve first on PATH
			// before executing run.sh so the real tools can never run here.
			checkCmd := fmt.Sprintf(
				`[ "$(command -v go)" = %q ] && [ "$(command -v mangosim)" = %q ] || { echo "stand-in not first on PATH" >&2; exit 77; }; %s`,
				fakeGo, fakeMangosim, substInput(runStep.Run, c.in),
			)
			cmd := exec.Command("bash", "-eo", "pipefail", "-c", checkCmd)
			cmd.Dir = ws
			env := envWithout("MANGOSIM_FAULTS", "MANGOSIM_SEEDS", "MANGOSIM_SCHED", "INPUT_FAULTS", "INPUT_SEEDS", "INPUT_SCHEDMODE", "INPUT_STD", "INPUT_PACKAGES", "INPUT_WORKING_DIRECTORY")
			env = append(env,
				"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"RUNNER_TEMP="+rt,
				"GITHUB_OUTPUT="+outFile,
				"GITHUB_ACTION_PATH="+actionDir,
				"FAKE_CAPTURE="+capFile,
				"FAKE_MANGOSIM_ARGS="+argsFile,
				"FAKE_GO_RC="+c.fakeRC,
			)
			for k, v := range runStep.Env {
				env = append(env, k+"="+substInput(v, c.in))
			}
			cmd.Env = env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			exitCode := 0
			if err := cmd.Run(); err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					exitCode = ee.ExitCode()
				} else {
					exitCode = -1
				}
				t.Fatalf("run step (exit %d): %v\nstderr:\n%s\nstdout:\n%s", exitCode, err, stderr.String(), stdout.String())
			}
			capBytes, capErr := os.ReadFile(capFile)
			if capErr != nil {
				outRaw, _ := os.ReadFile(outFile)
				t.Fatal(formatMissingCapture(capErr, exitCode, stderr.String(), stdout.String(), string(outRaw)))
			}
			gotCap := strings.TrimSpace(string(capBytes))
			if gotCap != c.wantCapture {
				t.Errorf("MANGOSIM_FAULTS capture = %q, want %q", gotCap, c.wantCapture)
			}
			gotArgs := strings.TrimSpace(readFile(t, argsFile))
			if gotArgs != c.wantEnvArgs {
				t.Errorf("mangosim env args = %q, want %q", gotArgs, c.wantEnvArgs)
			}
			gotOut := parseOutput(readFile(t, outFile))
			if gotOut["rc"] != c.wantOutRC {
				t.Errorf("run output rc = %q, want %q", gotOut["rc"], c.wantOutRC)
			}
		})
	}
}

// TestRunStepFaultsMissingCaptureDiag verifies that when run.sh exits early
// before invoking stand-in go (leaving the capture file missing), the
// diagnostic reports the stand-in's stderr, run.sh's exit code and
// GITHUB_OUTPUT. It also asserts run.sh's outputs whole: exit 0, output rc=2
// exactly, empty stdout and only the stand-in's stderr, so a script that
// writes a different rc, appends further output lines or falls through to
// go test fails too.
func TestRunStepFaultsMissingCaptureDiag(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	script, err := filepath.Abs("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "bin")
	ws := filepath.Join(dir, "ws")
	rt := filepath.Join(dir, "rt")
	for _, d := range []string{fakeBin, ws, rt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fakeMangosim := filepath.Join(fakeBin, "mangosim")
	if err := os.WriteFile(fakeMangosim, []byte("#!/usr/bin/env bash\necho 'fake-mangosim-stderr: env refused' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGo := filepath.Join(fakeBin, "go")
	if err := os.WriteFile(fakeGo, []byte("#!/usr/bin/env bash\necho 'go should not run' >&2\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dir, "output")
	if err := os.WriteFile(outFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	capFile := filepath.Join(dir, "capture")

	checkCmd := fmt.Sprintf(
		`[ "$(command -v go)" = %q ] && [ "$(command -v mangosim)" = %q ] || { echo "stand-in not first on PATH" >&2; exit 77; }; bash %q`,
		fakeGo, fakeMangosim, script,
	)
	cmd := exec.Command("bash", "-eo", "pipefail", "-c", checkCmd)
	cmd.Dir = ws
	cmd.Env = append(
		envWithout("MANGOSIM_FAULTS", "MANGOSIM_SEEDS", "MANGOSIM_SCHED", "INPUT_FAULTS", "INPUT_SEEDS", "INPUT_SCHEDMODE", "INPUT_STD", "INPUT_PACKAGES", "INPUT_WORKING_DIRECTORY"),
		"PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"RUNNER_TEMP="+rt,
		"GITHUB_OUTPUT="+outFile,
		"INPUT_FAULTS=disk",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	exitCode := 0
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("unexpected run error: %v", err)
		}
	}
	_, capErr := os.ReadFile(capFile)
	if capErr == nil {
		t.Fatal("expected capture file to be missing when mangosim env fails")
	}
	outRaw, outErr := os.ReadFile(outFile)
	if outErr != nil {
		t.Fatalf("reading GITHUB_OUTPUT %s: %v", outFile, outErr)
	}
	diag := formatMissingCapture(capErr, exitCode, stderr.String(), stdout.String(), string(outRaw))
	if exitCode != 0 {
		t.Errorf("run.sh exit code = %d, want 0 (the step records the failure in output rc, it does not exit non-zero):\n%s", exitCode, diag)
	}
	if got := string(outRaw); got != "rc=2\n" {
		t.Errorf("GITHUB_OUTPUT = %q, want exactly %q (whole contents, so rc=20 or appended output lines fail):\n%s", got, "rc=2\n", diag)
	}
	if got := stdout.String(); got != "" {
		t.Errorf("run.sh stdout = %q, want empty (stand-in go must not run):\n%s", got, diag)
	}
	if got, want := stderr.String(), "fake-mangosim-stderr: env refused\n"; got != want {
		t.Errorf("run.sh stderr = %q, want exactly %q (only the stand-in mangosim's saved stderr):\n%s", got, want, diag)
	}
	for _, want := range []string{"run.sh exit=0", "fake-mangosim-stderr: env refused", "rc=2"} {
		if !strings.Contains(diag, want) {
			t.Errorf("missing-capture diagnostic does not contain %q:\n%s", want, diag)
		}
	}
}

// TestActionCrashStoreFaultFail runs the action end-to-end against
// examples/crashstore with MANGOSIM_DEMO_BUG=1 (where TestStoreSurvivesPowerLoss
// rolls up as fault-fail): default inputs fail the job, fault-fail: false
// passes it and says so in the summary, and an unknown faults profile is
// refused by mangosim exec and fails the job.
func TestActionCrashStoreFaultFail(t *testing.T) {
	ws, _, modRoot := skipUnlessLocalRun(t)
	a := load(t)
	workdir := filepath.Join(filepath.Base(modRoot), "examples", "crashstore")
	if _, err := os.Stat(filepath.Join(ws, workdir, "store_test.go")); err != nil {
		t.Skipf("no %s under %s", workdir, ws)
	}
	pkg := strings.TrimSuffix(examplePkg(t, modRoot), "/examples/flaky") + "/examples/crashstore"
	t.Cleanup(func() { os.RemoveAll(filepath.Join(modRoot, "mangosim-out", "exec", filepath.FromSlash(pkg))) })
	t.Setenv("MANGOSIM_DEMO_BUG", "1")

	t.Run("default fails on fault-fail", func(t *testing.T) {
		r := runAction(t, a, map[string]string{"working-directory": workdir, "seeds": "1:10"}, ws)
		if got := r.exit[enforceStep]; got != 1 {
			t.Errorf("%q exit = %d, want 1 (reason %q)", enforceStep, got, r.outputs["collect"]["reason"])
		}
		if got := r.outputs["collect"]["failed"]; got != "true" {
			t.Errorf("failed output = %q, want true", got)
		}
		rep := readFile(t, filepath.Join(r.artifactDir, "report.json"))
		if !strings.Contains(rep, `"fault-fail"`) {
			t.Errorf("report.json has no fault-fail rollup:\n%s", rep)
		}
	})

	t.Run("fault-fail false passes and notes it", func(t *testing.T) {
		r := runAction(t, a, map[string]string{"working-directory": workdir, "seeds": "1:10", "fault-fail": "false"}, ws)
		if got := r.exit[enforceStep]; got != 0 {
			t.Errorf("%q exit = %d, want 0 (reason %q)", enforceStep, got, r.outputs["collect"]["reason"])
		}
		if got := r.outputs["collect"]["failed"]; got != "false" {
			t.Errorf("failed output = %q, want false", got)
		}
		if !strings.Contains(r.summary, "`fault-fail` results did not fail the job") {
			t.Errorf("summary lacks fault-fail note:\n%s", r.summary)
		}
		rep := readFile(t, filepath.Join(r.artifactDir, "report.json"))
		if !strings.Contains(rep, `"fault-fail"`) {
			t.Errorf("report.json has no fault-fail rollup:\n%s", rep)
		}
	})

	t.Run("unknown faults profile refused by mangosim exec", func(t *testing.T) {
		r := runAction(t, a, map[string]string{"working-directory": workdir, "seeds": "1:1", "faults": "bogus"}, ws)
		if got := r.exit[enforceStep]; got != 1 {
			t.Errorf("%q exit = %d, want 1 (reason %q)", enforceStep, got, r.outputs["collect"]["reason"])
		}
		if rc := r.outputs["run"]["rc"]; rc == "" || rc == "0" {
			t.Errorf("run step rc = %q, want non-zero", rc)
		}
		logText := readFile(t, filepath.Join(r.artifactDir, "test.log"))
		if !strings.Contains(logText, "MANGOSIM_FAULTS") {
			t.Errorf("test.log does not mention MANGOSIM_FAULTS refusal:\n%s", logText)
		}
	})
}

// raceListFixture is the output of `go list` for a module with one package
// that imports the crash kit, one that does not, and four near misses: a
// suffix, a child package, a prefixed path and the kit's own package.
const raceListFixture = `example.com/m/kv go.escoza.com/mangosim/mangosim/crashtest testing
example.com/m/plain testing
example.com/m/near go.escoza.com/mangosim/mangosim/crashtestx
example.com/m/sub go.escoza.com/mangosim/mangosim/crashtest/sub
example.com/m/pre example.com/go.escoza.com/mangosim/mangosim/crashtest
example.com/m/xt testing go.escoza.com/mangosim/mangosim/crashtest
go.escoza.com/mangosim/mangosim/crashtest testing
`

// raceGoScript is a stand-in go for race.sh. It records each call as the
// arguments, a tab, then the Go env it saw, prints FAKE_GO_LIST for `list`,
// and exits FAKE_LIST_RC, FAKE_BUILD_RC and FAKE_TEST_RC for list, build and
// test.
const raceGoScript = `#!/usr/bin/env bash
printf '%s\tGOOS=%s GOARCH=%s GOWORK=%s GOFLAGS=%s\n' "$*" "${GOOS-<unset>}" "${GOARCH-<unset>}" "${GOWORK-<unset>}" "${GOFLAGS-<unset>}" >> "${FAKE_GO_CALLS:?}"
case "${1:-}" in
  list)
    cat "${FAKE_GO_LIST:?}"
    exit "${FAKE_LIST_RC:-0}"
    ;;
  build)
    exit "${FAKE_BUILD_RC:-0}"
    ;;
  test)
    exit "${FAKE_TEST_RC:-0}"
    ;;
esac
exit 0
`

// raceRun is what one run of race.sh produced.
type raceRun struct {
	out    map[string]string // GITHUB_OUTPUT as parsed
	raw    string            // GITHUB_OUTPUT as written
	stdout string            // combined stdout and stderr
	calls  []string          // one "<args>\t<go env>" line per go call
}

// callArgs returns the arguments of one recorded go call.
func callArgs(line string) string {
	args, _, _ := strings.Cut(line, "\t")
	return args
}

// callEnv returns the Go env (GOOS, GOARCH, GOWORK, GOFLAGS) of one recorded
// go call.
func callEnv(line string) string {
	_, env, _ := strings.Cut(line, "\t")
	return env
}

// raceCallsWith returns the recorded calls whose arguments start with prefix.
func raceCallsWith(calls []string, prefix string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(callArgs(c), prefix) {
			out = append(out, callArgs(c))
		}
	}
	return out
}

// countOutput counts the lines of GITHUB_OUTPUT that set name.
func countOutput(raw, name string) int {
	n := 0
	for _, l := range strings.Split(raw, "\n") {
		if strings.HasPrefix(l, name+"=") {
			n++
		}
	}
	return n
}

// runRaceStep runs race.sh with a stand-in go first on PATH. A nil listFile
// uses raceListFixture; env overrides the defaults below (including PATH, to
// use the real go). The script must exit 0.
func runRaceStep(t *testing.T, env map[string]string, listFile string) raceRun {
	t.Helper()
	for _, tool := range []string{"bash", "awk", "paste", "tee"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	script, err := filepath.Abs("race.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(raceGoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rt := filepath.Join(dir, "rt")
	wd := filepath.Join(dir, "wd")
	for _, d := range []string{rt, wd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if listFile == "" {
		listFile = filepath.Join(dir, "list")
		if err := os.WriteFile(listFile, []byte(raceListFixture), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(dir, "calls")
	out := filepath.Join(dir, "output")
	if err := os.WriteFile(out, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	base := map[string]string{
		"PATH":                    bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"RUNNER_TEMP":             rt,
		"GITHUB_OUTPUT":           out,
		"FAKE_GO_CALLS":           calls,
		"FAKE_GO_LIST":            listFile,
		"INPUT_WORKING_DIRECTORY": wd,
	}
	for k, v := range env {
		base[k] = v
	}
	cmd := exec.Command("bash", script)
	cmd.Dir = wd
	cmd.Env = envWithout("GOOS", "GOARCH", "GOWORK", "GOFLAGS", "PATH", "INPUT_RACE", "INPUT_PACKAGES",
		"INPUT_WORKING_DIRECTORY", "RUNNER_TEMP", "GITHUB_OUTPUT", "FAKE_GO_CALLS",
		"FAKE_GO_LIST", "FAKE_BUILD_RC", "FAKE_TEST_RC", "FAKE_LIST_RC")
	for k, v := range base {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("race.sh: %v\n%s", err, b)
	}
	ob, _ := os.ReadFile(out)
	cb, _ := os.ReadFile(calls)
	var callsSeen []string
	for _, l := range strings.Split(strings.TrimRight(string(cb), "\n"), "\n") {
		if l != "" {
			callsSeen = append(callsSeen, l)
		}
	}
	return raceRun{out: parseOutput(string(ob)), raw: string(ob), stdout: string(b), calls: callsSeen}
}

// TestRaceStepSelect checks which packages the race step selects: only the
// exact kit import path in a test import field counts, all takes the packages
// as given without go list, and off calls go at all.
func TestRaceStepSelect(t *testing.T) {
	noMatch := filepath.Join(t.TempDir(), "nomatch")
	if err := os.WriteFile(noMatch, []byte("example.com/m/plain testing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name                 string
		env                  map[string]string
		listFile             string
		wantStatus, wantPkgs string
		wantTest             string // "" means go test must not run
	}{
		{"auto selects exact kit importers", map[string]string{"INPUT_RACE": "auto"}, "", "pass",
			"example.com/m/kv example.com/m/xt", "test -race -count=1 example.com/m/kv example.com/m/xt"},
		{"kit selects exact kit importers", map[string]string{"INPUT_RACE": "kit"}, "", "pass",
			"example.com/m/kv example.com/m/xt", "test -race -count=1 example.com/m/kv example.com/m/xt"},
		{"all runs the packages as given", map[string]string{"INPUT_RACE": "all", "INPUT_PACKAGES": "./a ./b"}, "", "pass",
			"./a ./b", "test -race -count=1 ./a ./b"},
		{"off runs nothing", map[string]string{"INPUT_RACE": "off"}, "", "off", "", ""},
		{"no match is none", map[string]string{"INPUT_RACE": "auto"}, noMatch, "none", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runRaceStep(t, c.env, c.listFile)
			if got.out["status"] != c.wantStatus {
				t.Errorf("status = %q, want %q\n%s", got.out["status"], c.wantStatus, got.stdout)
			}
			if got.out["mode"] != c.env["INPUT_RACE"] {
				t.Errorf("mode = %q, want %q", got.out["mode"], c.env["INPUT_RACE"])
			}
			if got.out["packages"] != c.wantPkgs {
				t.Errorf("packages = %q, want %q", got.out["packages"], c.wantPkgs)
			}
			tests := raceCallsWith(got.calls, "test ")
			if c.wantTest == "" {
				if len(tests) != 0 {
					t.Errorf("go test ran: %v", tests)
				}
			} else if len(tests) != 1 || tests[0] != c.wantTest {
				t.Errorf("go test calls = %v, want exactly [%q]", tests, c.wantTest)
			}
			if c.wantStatus == "off" && len(got.calls) != 0 {
				t.Errorf("off called go: %v", got.calls)
			}
			if c.env["INPUT_RACE"] == "all" && len(raceCallsWith(got.calls, "list ")) != 0 {
				t.Errorf("all called go list: %v", raceCallsWith(got.calls, "list "))
			}
			if c.wantStatus == "pass" {
				if got.out["rc"] != "0" {
					t.Errorf("rc = %q, want 0", got.out["rc"])
				}
				if got.out["log"] == "" {
					t.Error("log is empty for a run")
				}
			} else if got.out["rc"] != "" || got.out["log"] != "" {
				t.Errorf("rc = %q, log = %q, want both empty for status %s", got.out["rc"], got.out["log"], c.wantStatus)
			}
			for _, k := range []string{"mode", "status", "rc", "packages", "log"} {
				if n := countOutput(got.raw, k); n != 1 {
					t.Errorf("output %s written %d times, want 1:\n%s", k, n, got.raw)
				}
			}
		})
	}
}

// TestRaceStepPackagesSanitised checks that the packages output is one
// sanitised line on every path. Under all it is the raw INPUT_PACKAGES, which
// a YAML block scalar makes multi-line; run.sh word-splits such a value, so the
// race step must accept it without writing extra GITHUB_OUTPUT lines (the
// runner rejects a file command without "=") or letting a crafted line
// override status.
func TestRaceStepPackagesSanitised(t *testing.T) {
	cases := []struct {
		name        string
		packages    string
		wantPkgs    string
		wantStatus  string
		wantTestRCS string
	}{
		{"multi-line block scalar", "./a\n./b\n", "./a?./b?", "pass", "0"},
		{"crafted status line", "./x\nstatus=pass", "./x?status=pass", "fail", "1"},
		{"crafted error annotation", "./x\n::error::boom", "./x?::error::boom", "fail", "1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runRaceStep(t, map[string]string{
				"INPUT_RACE":     "all",
				"INPUT_PACKAGES": c.packages,
				"FAKE_TEST_RC":   c.wantTestRCS,
			}, "")
			if got.out["packages"] != c.wantPkgs {
				t.Errorf("packages = %q, want %q", got.out["packages"], c.wantPkgs)
			}
			if got.out["status"] != c.wantStatus {
				t.Errorf("status = %q, want %q (a packages line must not set it)", got.out["status"], c.wantStatus)
			}
			for _, k := range []string{"mode", "status", "rc", "packages", "log"} {
				if n := countOutput(got.raw, k); n != 1 {
					t.Errorf("output %s written %d times, want 1:\n%s", k, n, got.raw)
				}
			}
			for _, l := range strings.Split(strings.TrimRight(got.raw, "\n"), "\n") {
				if strings.HasPrefix(l, "::error::") || (strings.HasPrefix(l, "status=") && l != "status="+c.wantStatus) {
					t.Errorf("GITHUB_OUTPUT has an injected line %q:\n%s", l, got.raw)
				}
			}
			if !strings.Contains(got.stdout, "packages="+c.wantPkgs) {
				t.Errorf("the log line does not show the sanitised packages:\n%s", got.stdout)
			}
		})
	}
}

// TestRaceStepStatus checks the race step's mode, status, rc and log for a
// passing run, a failing run, a runner that cannot build -race (warned and
// skipped under auto, failed under kit and all), a failed go list, an unset
// input (the default auto), an explicit empty input (fail closed), an unknown
// input and a missing working directory. Every row exits 0 and writes the five
// outputs once.
func TestRaceStepStatus(t *testing.T) {
	missingWD := filepath.Join(t.TempDir(), "does-not-exist")
	cases := []struct {
		name        string
		env         map[string]string
		wantMode    string
		wantStatus  string
		wantRC      string
		wantText    string
		wantLog     bool
		wantWarning bool
	}{
		{"go test passes", nil, "auto", "pass", "0", "", true, false},
		{"go test fails", map[string]string{"FAKE_TEST_RC": "1"}, "auto", "fail", "1", "", true, false},
		{"auto cannot build warns and skips", map[string]string{"INPUT_RACE": "auto", "FAKE_BUILD_RC": "1"}, "auto", "norace", "", "::warning::", false, true},
		{"kit cannot build fails the job", map[string]string{"INPUT_RACE": "kit", "FAKE_BUILD_RC": "1"}, "kit", "norace", "", "", false, false},
		{"all cannot build fails the job", map[string]string{"INPUT_RACE": "all", "FAKE_BUILD_RC": "1"}, "all", "norace", "", "", false, false},
		{"go list fails", map[string]string{"FAKE_LIST_RC": "1"}, "auto", "error", "", "", false, false},
		{"explicit empty input fails closed", map[string]string{"INPUT_RACE": ""}, "error", "error", "", "<empty>", false, false},
		{"unknown input", map[string]string{"INPUT_RACE": "sometimes"}, "error", "error", "", "auto, kit, all or off", false, false},
		{"missing working directory", map[string]string{"INPUT_WORKING_DIRECTORY": missingWD}, "auto", "error", "", "", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := runRaceStep(t, c.env, "")
			if got.out["mode"] != c.wantMode {
				t.Errorf("mode = %q, want %q\n%s", got.out["mode"], c.wantMode, got.stdout)
			}
			if got.out["status"] != c.wantStatus {
				t.Errorf("status = %q, want %q\n%s", got.out["status"], c.wantStatus, got.stdout)
			}
			if got.out["rc"] != c.wantRC {
				t.Errorf("rc = %q, want %q", got.out["rc"], c.wantRC)
			}
			if c.wantLog {
				if got.out["log"] == "" {
					t.Error("log is empty for a run")
				} else if _, err := os.Stat(got.out["log"]); err != nil {
					t.Errorf("log path: %v", err)
				}
			} else if got.out["log"] != "" {
				t.Errorf("log = %q, want empty when the run did not happen", got.out["log"])
			}
			if hasWarn := strings.Contains(got.stdout, "::warning::"); hasWarn != c.wantWarning {
				t.Errorf("warning line present = %v, want %v\n%s", hasWarn, c.wantWarning, got.stdout)
			}
			if c.wantText != "" && !strings.Contains(got.stdout, c.wantText) {
				t.Errorf("output lacks %q:\n%s", c.wantText, got.stdout)
			}
			if c.name == "unknown input" && !strings.Contains(got.stdout, "sometimes") {
				t.Errorf("the unknown-input message does not name the value:\n%s", got.stdout)
			}
			for _, k := range []string{"mode", "status", "rc", "packages", "log"} {
				if n := countOutput(got.raw, k); n != 1 {
					t.Errorf("output %s written %d times, want 1:\n%s", k, n, got.raw)
				}
			}
		})
	}
}

// TestRaceStepNativeEnv checks that a job-level GOOS=wasip1 GOARCH=wasm never
// reaches a go call of the race step: it would turn the native run into a wasm
// build.
func TestRaceStepNativeEnv(t *testing.T) {
	got := runRaceStep(t, map[string]string{"INPUT_RACE": "auto", "GOOS": "wasip1", "GOARCH": "wasm"}, "")
	if len(got.calls) == 0 {
		t.Fatal("go was never called")
	}
	if len(raceCallsWith(got.calls, "test ")) == 0 {
		t.Fatalf("go test never ran: %v", got.calls)
	}
	for _, c := range got.calls {
		if strings.Contains(c, "GOOS=wasip1") {
			t.Errorf("go saw GOOS=wasip1: %q", c)
		}
		if strings.Contains(c, "GOARCH=wasm") {
			t.Errorf("go saw GOARCH=wasm: %q", c)
		}
	}
}

// TestRaceStepProbeEnv checks that the -race probe build does not inherit the
// user module's Go env. The probe builds a synthetic module in RUNNER_TEMP, so
// a job-level GOWORK or GOFLAGS that names files in the workspace would make
// it fail there and report norace on a runner that can build -race, skipping
// the run under auto (or failing a clean job under kit and all).
func TestRaceStepProbeEnv(t *testing.T) {
	got := runRaceStep(t, map[string]string{
		"INPUT_RACE": "auto",
		"GOWORK":     "/workspace/go.work",
		"GOFLAGS":    "-modfile=go.alt.mod",
	}, "")
	builds := raceCallsWith(got.calls, "build ")
	if len(builds) != 1 {
		t.Fatalf("go build calls = %d, want 1: %v", len(builds), got.calls)
	}
	var buildLine string
	for _, c := range got.calls {
		if strings.HasPrefix(callArgs(c), "build ") {
			buildLine = c
		}
	}
	env := callEnv(buildLine)
	for _, want := range []string{"GOWORK=off", "GOFLAGS=<unset>"} {
		if !strings.Contains(env, want) {
			t.Errorf("probe build env = %q, want %s", env, want)
		}
	}
	for _, bad := range []string{"GOWORK=/workspace/go.work", "GOFLAGS=-modfile"} {
		if strings.Contains(env, bad) {
			t.Errorf("probe build inherited %s: %q", bad, env)
		}
	}
	if got.out["status"] != "pass" {
		t.Errorf("status = %q, want pass: the probe must not see the job's Go env\n%s", got.out["status"], got.stdout)
	}
}

// TestRaceStepReal runs the race step with the real go on a temp module whose
// test has a data race, and requires status=fail. It skips, naming why, where
// go build -race cannot build on this box.
func TestRaceStepReal(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not found")
	}
	probe := t.TempDir()
	if err := os.WriteFile(filepath.Join(probe, "go.mod"), []byte("module probe\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probe, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := exec.Command(goTool, "build", "-race", "-o", os.DevNull, ".")
	build.Dir = probe
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("go build -race fails on this box, so the native race run cannot be exercised: %v\n%s", err, out)
	}

	mod := t.TempDir()
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module racer\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "racer.go"), []byte("package racer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const raceTest = `package racer

import (
	"sync"
	"testing"
)

func TestRace(t *testing.T) {
	var wg sync.WaitGroup
	x := 0
	wg.Add(2)
	go func() { defer wg.Done(); x++ }()
	go func() { defer wg.Done(); x++ }()
	wg.Wait()
}
`
	if err := os.WriteFile(filepath.Join(mod, "race_test.go"), []byte(raceTest), 0o644); err != nil {
		t.Fatal(err)
	}
	// A job-level GOWORK and GOFLAGS that name files in the workspace must not
	// reach the probe: with them inherited, a runner that can build -race
	// reports norace, and the race run is skipped under auto or a clean job
	// fails under all.
	goWork := filepath.Join(t.TempDir(), "go.work")
	if err := os.WriteFile(goWork, []byte("go 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"plain", map[string]string{}},
		{"job GOWORK and GOFLAGS", map[string]string{"GOWORK": goWork, "GOFLAGS": "-modfile=go.alt.mod"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{
				"INPUT_RACE":              "all",
				"INPUT_WORKING_DIRECTORY": mod,
				"PATH":                    os.Getenv("PATH"), // the real go, not the stand-in
			}
			for k, v := range c.env {
				env[k] = v
			}
			got := runRaceStep(t, env, "")
			if got.out["status"] != "fail" {
				t.Errorf("status = %q, want fail (a data race)\n%s", got.out["status"], got.stdout)
			}
			if got.out["rc"] == "" || got.out["rc"] == "0" {
				t.Errorf("rc = %q, want non-zero", got.out["rc"])
			}
		})
	}
}

// TestCollectRaceVerdict feeds collect.sh every race status under every input
// value, on a report set that otherwise passes, and checks the verdict and the
// reason against the race table; then on a report set that fails by itself,
// where the race reason is added after the existing one; then that the race
// values cannot inject lines into GITHUB_OUTPUT, the summary or REPRO.md.
func TestCollectRaceVerdict(t *testing.T) {
	okLog := "ok\tm/a\t1.0s\n"
	okReports := map[string][]string{"m/a": {"stable-pass"}}
	failLog := "FAIL\tm/a\t1.0s\nFAIL\n"
	failReports := map[string][]string{"m/a": {"stable-fail"}}

	want := func(mode, status string) (string, string) {
		if mode == "off" {
			if status == "" || status == "off" {
				return "false", ""
			}
			return "true", "native race step ran although race is off"
		}
		switch status {
		case "pass", "none", "off":
			return "false", ""
		case "fail":
			return "true", "native race step: go test -race exit 1"
		case "norace":
			if mode == "kit" || mode == "all" {
				return "true", "native race step: go test -race cannot build on this runner"
			}
			return "false", ""
		default:
			return "true", "native race step gave no result"
		}
	}
	shownStatus := func(status string) string {
		if status == "" {
			return "missing"
		}
		return status
	}

	for _, mode := range []string{"auto", "kit", "all", "off"} {
		for _, status := range []string{"pass", "fail", "norace", "none", "off", "error", "", "bogus"} {
			mode, status := mode, status
			t.Run(mode+"/"+status, func(t *testing.T) {
				rc := "0"
				if status == "fail" {
					rc = "1"
				}
				got := runCollect(t, fakeRun{
					rc: "0", log: okLog, reports: okReports,
					raceMode: strPtr(mode), raceStatus: strPtr(status), raceRC: strPtr(rc),
				})
				wantFailed, wantReason := want(mode, status)
				checkCollectOutput(t, got, wantFailed)
				if got.reason != wantReason {
					t.Errorf("reason = %q, want %q", got.reason, wantReason)
				}
				for _, body := range []struct{ name, s string }{{"summary", got.summary}, {"REPRO.md", got.repro}} {
					if !strings.Contains(body.s, "## Native race step") {
						t.Errorf("%s has no race section:\n%s", body.name, body.s)
					}
					if !strings.Contains(body.s, "status: "+shownStatus(status)) {
						t.Errorf("%s does not show status %q:\n%s", body.name, shownStatus(status), body.s)
					}
				}
				if status == "fail" {
					for _, body := range []struct{ name, s string }{{"summary", got.summary}, {"REPRO.md", got.repro}} {
						if !strings.Contains(body.s, "go test -race -count=1") {
							t.Errorf("%s has no repeat command:\n%s", body.name, body.s)
						}
						if !strings.Contains(body.s, "run it in a shell where mangosim env was not evaluated") {
							t.Errorf("%s lacks the env note:\n%s", body.name, body.s)
						}
					}
				}
			})
		}
	}

	t.Run("existing reason kept and race reason last", func(t *testing.T) {
		cases := []struct {
			name     string
			fr       fakeRun
			wantRace string
		}{
			{"fail", fakeRun{rc: "1", log: failLog, reports: failReports,
				raceMode: strPtr("auto"), raceStatus: strPtr("fail"), raceRC: strPtr("1")},
				"native race step: go test -race exit 1"},
			{"ran although off", fakeRun{rc: "1", log: failLog, reports: failReports,
				raceMode: strPtr("off"), raceStatus: strPtr("pass")},
				"native race step ran although race is off"},
			{"kit cannot build", fakeRun{rc: "1", log: failLog, reports: failReports,
				raceMode: strPtr("kit"), raceStatus: strPtr("norace")},
				"native race step: go test -race cannot build on this runner"},
		}
		for _, c := range cases {
			got := runCollect(t, c.fr)
			checkCollectOutput(t, got, "true")
			if !strings.Contains(got.reason, "exit policy") {
				t.Errorf("%s: reason = %q, want the existing exit-policy reason", c.name, got.reason)
			}
			if !strings.HasSuffix(got.reason, c.wantRace) {
				t.Errorf("%s: reason = %q, want it to end with %q", c.name, got.reason, c.wantRace)
			}
		}
	})

	t.Run("race values cannot inject output lines", func(t *testing.T) {
		got := runCollect(t, fakeRun{
			rc: "0", log: okLog, reports: okReports,
			raceMode: strPtr("auto"), raceStatus: strPtr("fail"),
			raceRC: strPtr("1\n::error::rc"), racePkgs: strPtr("pkg\n::error::boom"),
		})
		checkCollectOutput(t, got, "true")
		for _, body := range []struct{ name, s string }{
			{"GITHUB_OUTPUT", got.raw}, {"summary", got.summary}, {"REPRO.md", got.repro},
		} {
			for _, l := range strings.Split(body.s, "\n") {
				if strings.HasPrefix(l, "::error::") {
					t.Errorf("%s has an injected line %q", body.name, l)
				}
			}
		}
		if !strings.Contains(got.summary, "pkg?::error::boom") {
			t.Errorf("the packages value is not sanitised in the summary:\n%s", got.summary)
		}
	})

	t.Run("collect reads the resolved mode, not INPUT_RACE", func(t *testing.T) {
		cases := []struct {
			name     string
			fr       fakeRun
			want     string
			wantFail string
		}{
			// RACE_MODE says off; a contradicting INPUT_RACE=auto must not be
			// parsed (it would report the exit-1 reason instead).
			{"mode off, input auto", fakeRun{rc: "0", log: okLog, reports: okReports,
				raceMode: strPtr("off"), raceStatus: strPtr("fail"), raceRC: strPtr("1"),
				inputRace: strPtr("auto")},
				"native race step ran although race is off", "true"},
			// RACE_MODE says auto; a contradicting INPUT_RACE=off must not be
			// parsed (it would report "ran although race is off").
			{"mode auto, input off", fakeRun{rc: "0", log: okLog, reports: okReports,
				raceMode: strPtr("auto"), raceStatus: strPtr("fail"), raceRC: strPtr("1"),
				inputRace: strPtr("off")},
				"native race step: go test -race exit 1", "true"},
			// No resolved mode and no status: the step did not run or died.
			{"no mode, no status", fakeRun{rc: "0", log: okLog, reports: okReports,
				raceMode: strPtr(""), raceStatus: strPtr("")},
				"native race step gave no result", "true"},
		}
		for _, c := range cases {
			got := runCollect(t, c.fr)
			checkCollectOutput(t, got, c.wantFail)
			if got.reason != c.want {
				t.Errorf("%s: reason = %q, want %q", c.name, got.reason, c.want)
			}
		}
	})
}
