package codecheck

// The public workflow, .github/workflows/ci.yml, read through a real YAML
// parser: a file GitHub cannot parse runs no job at all, which no line-wise
// check of scripts/ci_test.sh can see. Every key the workflow may hold is a
// field below (KnownFields), and the checks read the parsed tree: the
// triggers, the read-only token, the cancelling concurrency group, one job
// whose runner and display name read the matrix's os, whose ubuntu-latest
// entries are exactly `bash scripts/ci.sh --jobs` and which has no macos-latest
// entry (macOS runs on CircleCI for release tags only), each entry with its own time limit, actions
// pinned by a 40-hex SHA, and a setup-go that installs the version the
// toolchain step wrote.

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// ciWorkflow is the whole of the workflow file.
type ciWorkflow struct {
	Name        string            `yaml:"name"`        // the workflow's display name
	On          []string          `yaml:"on"`          // the events that start it
	Permissions map[string]string `yaml:"permissions"` // the token's scopes
	Concurrency struct {
		Group            string `yaml:"group"`              // the key a newer run replaces
		CancelInProgress bool   `yaml:"cancel-in-progress"` // the older run is cancelled
	} `yaml:"concurrency"` // one run per ref
	Jobs map[string]ciWorkflowJob `yaml:"jobs"` // by job id
}

// ciWorkflowJob is one job of the workflow.
type ciWorkflowJob struct {
	Name           string `yaml:"name"`            // the job's display name, an expression
	RunsOn         string `yaml:"runs-on"`         // the runner label, an expression
	TimeoutMinutes string `yaml:"timeout-minutes"` // the job's time limit, an expression
	Needs          string `yaml:"needs"`           // the job id this job waits for
	Strategy       struct {
		FailFast *bool `yaml:"fail-fast"` // nil when absent, which GitHub reads as true
		Matrix   struct {
			Include []ciWorkflowEntry `yaml:"include"` // one entry per job and runner
		} `yaml:"matrix"` // the job table
	} `yaml:"strategy"` // the matrix
	Steps []struct {
		Name            string            `yaml:"name"`              // the display name
		If              string            `yaml:"if"`                // the step condition
		ContinueOnError bool              `yaml:"continue-on-error"` // a failed step does not fail the job
		ID              string            `yaml:"id"`                // the id later steps read outputs by
		Uses            string            `yaml:"uses"`              // an action, owner/repo@ref
		Run             string            `yaml:"run"`               // a shell line
		Env             map[string]string `yaml:"env"`               // the step's environment
		With            map[string]string `yaml:"with"`              // the action's inputs
	} `yaml:"steps"` // in order
}

// ciWorkflowEntry is one matrix entry: a ci.sh job on a runner.
type ciWorkflowEntry struct {
	Job     string `yaml:"job"`     // the ci.sh job name
	OS      string `yaml:"os"`      // the runner label runs-on reads
	Minutes int    `yaml:"minutes"` // its time limit
}

// The runners an entry may name, and the jobs of the ubuntu-24.04-arm and macos-latest entries.
// There is no ubuntu-24.04-arm matrix entry: linux/arm64 is the separate portable-foreign job
// (ciForeignJob), which records the corpus itself and replays the files linux/amd64 recorded.
// There is no macos-latest entry since 2026-12-09, when macOS moved to CircleCI for release tags
// only (.circleci/config.yml; scripts/ci_test.sh's arm_jobs and mac_jobs say the same).
const (
	ciLinux = "ubuntu-latest"
	ciArm   = "ubuntu-24.04-arm"
	ciMac   = "macos-latest"
)

var ciArmJobs []string // nil: no ubuntu-24.04-arm matrix entry
var ciMacJobs []string // nil: no macos-latest entry

const (
	ciWorkflowPath = "../../.github/workflows/ci.yml"
	ciMatrixJob    = "ci"                // the matrix job's id
	ciForeignJob   = "portable-foreign"  // the separate linux/arm64 job's id
	ciArtifact     = "portable-artifact" // the artifact's name
	// ciArtifactPath is where the recording is written and downloaded: under runner.temp, outside
	// the checkout, so an untracked file cannot make the build stamp <rev>+dirty.
	ciArtifactPath     = "${{ runner.temp }}/" + ciArtifact
	ciUploadArtifact   = "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02"   // v4.6.2
	ciDownloadArtifact = "actions/download-artifact@d3f86a106a0bac45b974a628896c90dbdf5c8093" // v4.3.0
)

var ciUsesRE = regexp.MustCompile(`^(actions/(checkout|setup-go|upload-artifact|download-artifact)|codecov/codecov-action)@[0-9a-f]{40}$`)

// ciUploadIf is the portable upload's condition: the ubuntu-latest portable entry only.
const ciUploadIf = "matrix.job == 'portable' && matrix.os == 'ubuntu-latest'"

// ciTimeoutRE is the -timeout of ci.sh's go test lines, in whole minutes.
var ciTimeoutRE = regexp.MustCompile(`go test (?:-short )?-timeout ([0-9]+)m `)

// ciGoTestTimeout reads ci.sh's go test -timeout, which every go test job shares,
// and returns it in minutes.
func ciGoTestTimeout(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "ci.sh"))
	if err != nil {
		t.Fatal(err)
	}
	ms := ciTimeoutRE.FindAllSubmatch(b, -1)
	if len(ms) == 0 {
		t.Fatal("scripts/ci.sh: no go test -timeout <n>m line")
	}
	got := string(ms[0][1])
	for _, m := range ms[1:] {
		if string(m[1]) != got {
			t.Fatalf("scripts/ci.sh: go test -timeout %sm and %sm, want one value for every go test job", got, m[1])
		}
	}
	n, err := strconv.Atoi(got)
	if err != nil || n <= 0 {
		t.Fatalf("scripts/ci.sh: go test -timeout %qm is not a positive number of minutes", got)
	}
	return n
}

// ciCodecovIf is the codecov upload's condition: the ubuntu-latest test entry only, so a macos-latest
// run uploads no second coverage.out.
const ciCodecovIf = "matrix.job == 'test' && matrix.os == 'ubuntu-latest'"

// ciIsGoTestJob reports whether a ci.sh job runs go test with -timeout: test,
// test-host and test-cmd-<k>.
func ciIsGoTestJob(job string) bool { return job == "test" || strings.HasPrefix(job, "test-") }

// TestCIWorkflow parses the workflow and checks the parsed tree.
func TestCIWorkflow(t *testing.T) {
	b, err := os.ReadFile(ciWorkflowPath)
	if err != nil {
		t.Fatal(err)
	}
	w := ciDecode(t, b)
	if want := []string{"push", "pull_request"}; !reflect.DeepEqual(w.On, want) {
		t.Errorf("on: %q, want %q", w.On, want)
	}
	if want := map[string]string{"contents": "read"}; !reflect.DeepEqual(w.Permissions, want) {
		t.Errorf("permissions: %v, want %v", w.Permissions, want)
	}
	// The group holds the ref: one group for all refs would let a push to a pull request
	// cancel main's run.
	if !strings.Contains(w.Concurrency.Group, "${{ github.ref }}") || !w.Concurrency.CancelInProgress {
		t.Errorf("concurrency: %+v, want a group that holds ${{ github.ref }} and cancel-in-progress: true", w.Concurrency)
	}
	if len(w.Jobs) != 2 {
		t.Fatalf("jobs: %d, want two (the matrix job and portable-foreign)", len(w.Jobs))
	}
	for id, j := range w.Jobs {
		var p []string
		switch id {
		case ciMatrixJob:
			p = checkCIJob(t, id, j)
		case ciForeignJob:
			p = checkCIForeignJob(t, id, j)
		default:
			t.Errorf("job %s: want only %s and %s", id, ciMatrixJob, ciForeignJob)
		}
		for _, s := range p {
			t.Error(s)
		}
	}
}

// ciDecode parses the workflow with every key known.
func ciDecode(t *testing.T, b []byte) ciWorkflow {
	t.Helper()
	var w ciWorkflow
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&w); err != nil {
		t.Fatalf("%s does not parse as the workflow (GitHub would run no job): %v", ciWorkflowPath, err)
	}
	return w
}

// TestCIWorkflowStepKeys plants `if:` and `continue-on-error: true` on every step of the
// parsed workflow, generated from the step list: only the codecov upload step may hold
// either, and its two values are pinned, so a changed value there must fail too. The
// unplanted workflow is the positive control.
func TestCIWorkflowStepKeys(t *testing.T) {
	b, err := os.ReadFile(ciWorkflowPath)
	if err != nil {
		t.Fatal(err)
	}
	w := ciDecode(t, b)
	if len(w.Jobs) != 2 {
		t.Fatalf("jobs: %d, want two (the matrix job and portable-foreign)", len(w.Jobs))
	}
	for id, j := range w.Jobs {
		check := checkCIJob
		if id == ciForeignJob {
			check = checkCIForeignJob
		}
		if p := check(t, id, j); len(p) != 0 {
			t.Fatalf("positive control: job %s fails: %q", id, p)
		}
		if len(j.Steps) == 0 {
			t.Fatalf("job %s: no steps to plant on", id)
		}
		for i, s := range j.Steps {
			codecov := strings.HasPrefix(s.Uses, "codecov/codecov-action@")
			upload := strings.HasPrefix(s.Uses, "actions/upload-artifact@")
			for _, key := range []string{"if", "continue-on-error"} {
				t.Run(fmt.Sprintf("%s/step%d/%s", id, i, key), func(t *testing.T) {
					m := j
					m.Steps = append(m.Steps[:0:0], j.Steps...)
					switch {
					case key == "if" && (codecov || upload):
						m.Steps[i].If = "true"
					case key == "if":
						m.Steps[i].If = "matrix.job == 'lint'"
					case codecov:
						m.Steps[i].ContinueOnError = false
					default:
						m.Steps[i].ContinueOnError = true
					}
					if p := check(t, id, m); len(p) == 0 {
						t.Errorf("job %s step %d (%q): %s planted and the check passed", id, i, s.Name, key)
					}
				})
			}
		}
	}
}

// checkCIJob returns the ways the job differs from the pinned shape.
func checkCIJob(t *testing.T, id string, j ciWorkflowJob) (problems []string) {
	t.Helper()
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	// The runner reads the matrix: a fixed label runs the macos-latest entries on that label
	// and reports them green.
	if j.RunsOn != "${{ matrix.os }}" {
		bad("job %s: runs-on %q, want ${{ matrix.os }}", id, j.RunsOn)
	}
	if j.Name != "${{ matrix.job }} (${{ matrix.os }})" {
		bad("job %s: name %q, want ${{ matrix.job }} (${{ matrix.os }}), which tells the two runners' jobs of one name apart", id, j.Name)
	}
	if j.TimeoutMinutes != "${{ matrix.minutes }}" {
		bad("job %s: timeout-minutes %q, want ${{ matrix.minutes }}", id, j.TimeoutMinutes)
	}
	if j.Strategy.FailFast == nil || *j.Strategy.FailFast {
		bad("job %s: fail-fast must be false, so one red job does not cancel the others", id)
	}
	out, err := exec.Command("bash", filepath.Join("..", "..", "scripts", "ci.sh"), "--jobs").Output()
	if err != nil {
		t.Fatalf("bash scripts/ci.sh --jobs: %v", err)
	}
	var got, arm, mac []string
	seen := map[[2]string]bool{}
	limit, gotests := ciGoTestTimeout(t), 0
	for _, e := range j.Strategy.Matrix.Include {
		switch e.OS {
		case ciLinux:
			got = append(got, e.Job)
		case ciArm:
			arm = append(arm, e.Job)
		case ciMac:
			mac = append(mac, e.Job)
		default:
			bad("job %s: matrix entry %q has os %q, want %s, %s or %s", id, e.Job, e.OS, ciLinux, ciArm, ciMac)
		}
		if k := [2]string{e.Job, e.OS}; seen[k] {
			bad("job %s: matrix entry %q on %q appears twice", id, e.Job, e.OS)
		} else {
			seen[k] = true
		}
		if e.Minutes <= 0 {
			bad("job %s: matrix entry %q has minutes %d, want a positive limit", id, e.Job, e.Minutes)
		}
		// Over go test's -timeout, so that go test's goroutine dump comes before the
		// runner kills the job.
		if ciIsGoTestJob(e.Job) {
			gotests++
			if e.Minutes <= limit {
				bad("job %s: matrix entry %q has minutes %d, want more than go test -timeout %dm", id, e.Job, e.Minutes, limit)
			}
		}
	}
	if gotests == 0 {
		bad("job %s: the matrix holds no go test job (test, test-<name>)", id)
	}
	// portable-foreign is the separate job below, not a matrix entry: it needs this job's
	// artifact.
	var want []string
	for _, job := range strings.Fields(string(out)) {
		if job != ciForeignJob {
			want = append(want, job)
		}
	}
	if len(want) == 0 || !reflect.DeepEqual(got, want) {
		bad("job %s: the %s entries are %q, want `ci.sh --jobs` minus %s: %q", id, ciLinux, got, ciForeignJob, want)
	}
	if len(arm) != len(ciArmJobs) || (len(arm) > 0 && !reflect.DeepEqual(arm, ciArmJobs)) {
		bad("job %s: the %s entries are %q, want exactly %q", id, ciArm, arm, ciArmJobs)
	}
	if len(mac) != len(ciMacJobs) || (len(mac) > 0 && !reflect.DeepEqual(mac, ciMacJobs)) {
		bad("job %s: the %s entries are %q, want exactly %q", id, ciMac, mac, ciMacJobs)
	}
	gover, setup, runs, upload, artifacts := "", 0, 0, 0, 0
	ciRun := "bash scripts/ci.sh ${{ matrix.job }}"
	wantArtifactEnv := map[string]string{"MANGOSIM_PORTABLE_ARTIFACT": ciArtifactPath}
	for i, s := range j.Steps {
		codecov := strings.HasPrefix(s.Uses, "codecov/codecov-action@")
		up := strings.HasPrefix(s.Uses, "actions/upload-artifact@")
		// Only the codecov upload and the portable artifact upload may carry if:; only codecov
		// may carry continue-on-error (a skipped or failure-tolerant ci.sh, setup-go, checkout or
		// download step would report a red suite green).
		if !codecov && !up && s.If != "" {
			bad("step %d (%q): if %q, want no if: on any step but the codecov and portable uploads", i, s.Name, s.If)
		}
		if !codecov && s.ContinueOnError {
			bad("step %d (%q): continue-on-error true, want it on the codecov upload alone", i, s.Name)
		}
		switch {
		case s.Uses != "":
			if !ciUsesRE.MatchString(s.Uses) {
				bad("step %d: uses %q, want actions/checkout, actions/setup-go, actions/upload-artifact, actions/download-artifact or codecov/codecov-action at a 40-hex SHA", i, s.Uses)
			}
			if codecov {
				upload++
				// The whole map, so an extra input (url, use_oidc, override_commit) fails.
				// continue-on-error keeps the job green; fail_ci_if_error true makes a failed
				// signature or checksum check stop the CLI before it sees the token.
				wantWith := map[string]string{"files": "coverage.out", "disable_search": "true", "fail_ci_if_error": "true", "token": "${{ secrets.CODECOV_TOKEN }}"}
				if s.If != ciCodecovIf || !s.ContinueOnError || !reflect.DeepEqual(s.With, wantWith) {
					bad("step %d: codecov upload has if %q, continue-on-error %v, with %v, want the ubuntu-latest test job only, continue-on-error true and exactly %v", i, s.If, s.ContinueOnError, s.With, wantWith)
				}
				if runs != 1 {
					bad("step %d: the codecov upload runs before the ci.sh step has written coverage.out", i)
				}
			}
			if up {
				artifacts++
				if s.Uses != ciUploadArtifact {
					bad("step %d: upload uses %q, want the pinned %q", i, s.Uses, ciUploadArtifact)
				}
				// if-no-files-found: error makes a dropped MANGOSIM_PORTABLE_ARTIFACT fail the
				// run instead of shipping an empty artifact.
				wantWith := map[string]string{"name": ciArtifact, "path": ciArtifactPath, "if-no-files-found": "error"}
				if s.If != ciUploadIf || s.ContinueOnError || !reflect.DeepEqual(s.With, wantWith) {
					bad("step %d: portable upload has if %q, continue-on-error %v, with %v, want the ubuntu-latest portable entry only and exactly %v", i, s.If, s.ContinueOnError, s.With, wantWith)
				}
				if runs != 1 {
					bad("step %d: the portable upload runs before the ci.sh step has written the artifact", i)
				}
			}
			if i == 0 && !strings.HasPrefix(s.Uses, "actions/checkout@") {
				bad("step 0: uses %q, want the checkout first", s.Uses)
			}
			if strings.HasPrefix(s.Uses, "actions/setup-go@") {
				setup++
				if gover == "" || s.With["go-version"] != "${{ steps."+gover+".outputs.version }}" {
					bad("step %d: setup-go's go-version %q is not the output of an earlier toolchain step (id %q)", i, s.With["go-version"], gover)
				}
			}
		case strings.Contains(s.Run, "$GITHUB_OUTPUT"):
			gover = s.ID
		case s.Run == ciRun:
			runs++
			if setup == 0 {
				bad("step %d: ci.sh runs before setup-go has installed the toolchain", i)
			}
			if !reflect.DeepEqual(s.Env, wantArtifactEnv) {
				bad("step %d: env %v, want %v so the portable entry writes the artifact", i, s.Env, wantArtifactEnv)
			}
		default:
			bad("step %d (%q): neither an action, the toolchain step nor %s", i, s.Name, ciRun)
		}
		if s.Run != ciRun && len(s.Env) != 0 {
			bad("step %d (%q): env %v, want none but the ci.sh step's MANGOSIM_PORTABLE_ARTIFACT", i, s.Name, s.Env)
		}
	}
	if upload != 1 {
		bad("job %s: %d codecov upload steps, want one", id, upload)
	}
	if artifacts != 1 {
		bad("job %s: %d portable artifact upload steps, want one", id, artifacts)
	}
	if setup != 1 || runs != 1 {
		bad("job %s: %d setup-go steps and %d ci.sh steps, want one each", id, setup, runs)
	}
	return problems
}

// checkCIForeignJob returns the ways the portable-foreign job differs from the pinned shape: it
// waits for the matrix job, runs on linux/arm64 under one time limit, downloads the portable
// entry's artifact through the pinned action, and replays it with no step that swallows a
// failure.
func checkCIForeignJob(t *testing.T, id string, j ciWorkflowJob) (problems []string) {
	t.Helper()
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if j.Needs != ciMatrixJob {
		bad("job %s: needs %q, want %s (the artifact's producer)", id, j.Needs, ciMatrixJob)
	}
	if j.RunsOn != ciArm {
		bad("job %s: runs-on %q, want %s", id, j.RunsOn, ciArm)
	}
	if j.TimeoutMinutes != "30" {
		bad("job %s: timeout-minutes %q, want 30", id, j.TimeoutMinutes)
	}
	if j.Name != "" {
		bad("job %s: display name %q, want none", id, j.Name)
	}
	if len(j.Strategy.Matrix.Include) != 0 {
		bad("job %s: %d matrix entries, want none (it is one job)", id, len(j.Strategy.Matrix.Include))
	}
	download, runs, setup, gover := 0, 0, 0, ""
	foreignRun := "bash scripts/ci.sh portable-foreign " + ciArtifactPath
	wantDownloadWith := map[string]string{"name": ciArtifact, "path": ciArtifactPath}
	// The checkout leaves no token in .git/config (macos-daily's jobs do the same).
	wantCheckoutWith := map[string]string{"persist-credentials": "false"}
	for i, s := range j.Steps {
		if s.If != "" || s.ContinueOnError {
			bad("step %d (%q): if %q, continue-on-error %v, want neither (a skipped or failure-tolerant step would hide a red foreign replay)", i, s.Name, s.If, s.ContinueOnError)
		}
		if len(s.Env) != 0 {
			bad("step %d (%q): env %v, want none", i, s.Name, s.Env)
		}
		switch {
		case s.Uses != "":
			if !ciUsesRE.MatchString(s.Uses) {
				bad("step %d: uses %q, want actions/checkout, actions/setup-go or actions/download-artifact at a 40-hex SHA", i, s.Uses)
			}
			if strings.HasPrefix(s.Uses, "actions/download-artifact@") {
				download++
				if s.Uses != ciDownloadArtifact {
					bad("step %d: download uses %q, want the pinned %q", i, s.Uses, ciDownloadArtifact)
				}
				if !reflect.DeepEqual(s.With, wantDownloadWith) {
					bad("step %d: download has with %v, want exactly %v", i, s.With, wantDownloadWith)
				}
			}
			if i == 0 && !strings.HasPrefix(s.Uses, "actions/checkout@") {
				bad("step 0: uses %q, want the checkout first", s.Uses)
			}
			if strings.HasPrefix(s.Uses, "actions/setup-go@") {
				setup++
				if gover == "" || s.With["go-version"] != "${{ steps."+gover+".outputs.version }}" {
					bad("step %d: setup-go's go-version %q is not the output of an earlier toolchain step (id %q)", i, s.With["go-version"], gover)
				}
			}
			if strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
				bad("step %d: the foreign job must not upload an artifact", i)
			}
			if i == 0 && !reflect.DeepEqual(s.With, wantCheckoutWith) {
				bad("step 0: checkout with %v, want exactly %v (the token is not persisted in .git/config)", s.With, wantCheckoutWith)
			}
		case strings.Contains(s.Run, "$GITHUB_OUTPUT"):
			gover = s.ID
		case s.Run == foreignRun:
			runs++
			if download != 1 {
				bad("step %d: portable-foreign runs before the artifact is downloaded", i)
			}
			if setup == 0 {
				bad("step %d: portable-foreign runs before setup-go has installed the toolchain", i)
			}
		default:
			bad("step %d (%q): neither an action, the toolchain step nor %s", i, s.Name, foreignRun)
		}
	}
	if download != 1 {
		bad("job %s: %d artifact download steps, want one", id, download)
	}
	if setup != 1 || runs != 1 {
		bad("job %s: %d setup-go steps and %d portable-foreign steps, want one each", id, setup, runs)
	}
	return problems
}

// TestCIWorkflowMatrixMutants plants one wrong matrix, runner, name or condition at a time on the
// parsed workflow: each must yield a problem. The unplanted workflow is the positive control.
// The names M1-M9 are those of the macOS CI plan's mutant list; M1 and M4, which planted on the
// macos-latest entries, now plant the same faults on ubuntu-latest and as an added macOS entry.
func TestCIWorkflowMatrixMutants(t *testing.T) {
	b, err := os.ReadFile(ciWorkflowPath)
	if err != nil {
		t.Fatal(err)
	}
	w := ciDecode(t, b)
	if len(w.Jobs) != 2 {
		t.Fatalf("jobs: %d, want two (the matrix job and portable-foreign)", len(w.Jobs))
	}
	j := w.Jobs[ciMatrixJob]
	// at finds the entry of a job on a runner.
	at := func(j *ciWorkflowJob, job, os string) int {
		for i, e := range j.Strategy.Matrix.Include {
			if e.Job == job && e.OS == os {
				return i
			}
		}
		t.Fatalf("the workflow has no %s entry on %s to plant on", job, os)
		return -1
	}
	drop := func(j *ciWorkflowJob, job, os string) {
		i := at(j, job, os)
		j.Strategy.Matrix.Include = append(j.Strategy.Matrix.Include[:i], j.Strategy.Matrix.Include[i+1:]...)
	}
	add := func(j *ciWorkflowJob, e ciWorkflowEntry) {
		j.Strategy.Matrix.Include = append(j.Strategy.Matrix.Include, e)
	}
	codecov := func(j *ciWorkflowJob) int {
		for i, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "codecov/codecov-action@") {
				return i
			}
		}
		t.Fatal("the workflow has no codecov step to plant on")
		return -1
	}
	uploadArtifact := func(j *ciWorkflowJob) int {
		for i, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
				return i
			}
		}
		t.Fatal("the workflow has no portable upload step to plant on")
		return -1
	}
	ciRunStep := func(j *ciWorkflowJob) int {
		for i, s := range j.Steps {
			if s.Run == "bash scripts/ci.sh ${{ matrix.job }}" {
				return i
			}
		}
		t.Fatal("the workflow has no ci.sh step to plant on")
		return -1
	}
	mutants := []struct {
		name string
		do   func(j *ciWorkflowJob)
	}{
		{"M1 os macos-13", func(j *ciWorkflowJob) { j.Strategy.Matrix.Include[at(j, "test", ciLinux)].OS = "macos-13" }},
		{"M2 ubuntu test removed", func(j *ciWorkflowJob) { drop(j, "test", ciLinux) }},
		{"M3 macos lint added", func(j *ciWorkflowJob) { add(j, ciWorkflowEntry{Job: "lint", OS: ciMac, Minutes: 3}) }},
		{"M4 macos quickstart added", func(j *ciWorkflowJob) { add(j, ciWorkflowEntry{Job: "quickstart", OS: ciMac, Minutes: 6}) }},
		{"M5 entry without os", func(j *ciWorkflowJob) { j.Strategy.Matrix.Include[at(j, "lint", ciLinux)].OS = "" }},
		{"M6 runs-on ubuntu-latest", func(j *ciWorkflowJob) { j.RunsOn = ciLinux }},
		{"M7 codecov if without the os clause", func(j *ciWorkflowJob) { j.Steps[codecov(j)].If = "matrix.job == 'test'" }},
		{"M8 a macos test entry added", func(j *ciWorkflowJob) { add(j, ciWorkflowEntry{Job: "test", OS: ciMac, Minutes: 30}) }},
		{"M9 job name removed", func(j *ciWorkflowJob) { j.Name = "" }},
		{"windows entry", func(j *ciWorkflowJob) { add(j, ciWorkflowEntry{Job: "test", OS: "windows-latest", Minutes: 30}) }},
		// An ubuntu entry swapped or renamed at the same count: the table's order and names are the
		// contract, and a length-only comparison would pass both.
		{"ubuntu entries in the wrong order", func(j *ciWorkflowJob) {
			i, k := at(j, "lint", ciLinux), at(j, "pin", ciLinux)
			e := j.Strategy.Matrix.Include
			e[i], e[k] = e[k], e[i]
		}},
		{"ubuntu entry renamed", func(j *ciWorkflowJob) { j.Strategy.Matrix.Include[at(j, "pin", ciLinux)].Job = "pin2" }},
		{"the old macos pair restored", func(j *ciWorkflowJob) {
			add(j, ciWorkflowEntry{Job: "test", OS: ciMac, Minutes: 30})
			add(j, ciWorkflowEntry{Job: "quickstart", OS: ciMac, Minutes: 6})
		}},
		{"ubuntu test below go test -timeout", func(j *ciWorkflowJob) { j.Strategy.Matrix.Include[at(j, "test", ciLinux)].Minutes = 1 }},
		{"macos test uploads coverage too", func(j *ciWorkflowJob) { j.Steps[codecov(j)].If = "matrix.job == 'test' || matrix.os == 'macos-latest'" }},
		// The portable entry and its artifact upload.
		{"portable entry dropped", func(j *ciWorkflowJob) { drop(j, "portable", ciLinux) }},
		{"foreign job added to the matrix", func(j *ciWorkflowJob) { add(j, ciWorkflowEntry{Job: ciForeignJob, OS: ciArm, Minutes: 30}) }},
		{"portable upload if dropped", func(j *ciWorkflowJob) { j.Steps[uploadArtifact(j)].If = "" }},
		{"portable upload if widened", func(j *ciWorkflowJob) { j.Steps[uploadArtifact(j)].If = "matrix.job == 'portable'" }},
		{"portable upload action unpinned", func(j *ciWorkflowJob) { j.Steps[uploadArtifact(j)].Uses = "actions/upload-artifact@v4" }},
		{"portable upload path changed", func(j *ciWorkflowJob) {
			s := j.Steps[uploadArtifact(j)]
			s.With["path"] = "elsewhere"
			j.Steps[uploadArtifact(j)] = s
		}},
		{"portable upload tolerates no files", func(j *ciWorkflowJob) {
			s := j.Steps[uploadArtifact(j)]
			s.With["if-no-files-found"] = "warn"
			j.Steps[uploadArtifact(j)] = s
		}},
		{"portable upload continue-on-error", func(j *ciWorkflowJob) { j.Steps[uploadArtifact(j)].ContinueOnError = true }},
		{"portable artifact env dropped", func(j *ciWorkflowJob) { j.Steps[ciRunStep(j)].Env = nil }},
		{"portable artifact env moved", func(j *ciWorkflowJob) {
			s := j.Steps[ciRunStep(j)]
			s.Env = map[string]string{"MANGOSIM_PORTABLE_ARTIFACT": "elsewhere"}
			j.Steps[ciRunStep(j)] = s
		}},
		// The artifact must stay outside the checkout: a file inside it makes the build stamp
		// <rev>+dirty, and replay then refuses the trace.
		{"portable artifact env back in the workspace", func(j *ciWorkflowJob) {
			s := j.Steps[ciRunStep(j)]
			s.Env = map[string]string{"MANGOSIM_PORTABLE_ARTIFACT": "${{ github.workspace }}/" + ciArtifact}
			j.Steps[ciRunStep(j)] = s
		}},
		{"portable upload path back in the workspace", func(j *ciWorkflowJob) {
			s := j.Steps[uploadArtifact(j)]
			s.With["path"] = "${{ github.workspace }}/" + ciArtifact
			j.Steps[uploadArtifact(j)] = s
		}},
		{"portable artifact env on another step", func(j *ciWorkflowJob) {
			s := j.Steps[0]
			s.Env = map[string]string{"MANGOSIM_PORTABLE_ARTIFACT": ciArtifactPath}
			j.Steps[0] = s
		}},
	}
	if p := checkCIJob(t, ciMatrixJob, j); len(p) != 0 {
		t.Fatalf("positive control: the matrix job fails: %q", p)
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			c := j
			c.Strategy.Matrix.Include = append([]ciWorkflowEntry(nil), j.Strategy.Matrix.Include...)
			c.Steps = append(c.Steps[:0:0], j.Steps...)
			for i := range c.Steps {
				c.Steps[i].With = maps.Clone(c.Steps[i].With)
				c.Steps[i].Env = maps.Clone(c.Steps[i].Env)
			}
			m.do(&c)
			if p := checkCIJob(t, ciMatrixJob, c); len(p) == 0 {
				t.Errorf("%s planted and the check passed", m.name)
			}
		})
	}
}

// TestCIForeignJobMutants plants one wrong line of the portable-foreign job at a time: each must
// yield a problem. The unplanted job is the positive control.
func TestCIForeignJobMutants(t *testing.T) {
	b, err := os.ReadFile(ciWorkflowPath)
	if err != nil {
		t.Fatal(err)
	}
	w := ciDecode(t, b)
	j, ok := w.Jobs[ciForeignJob]
	if !ok {
		t.Fatalf("the workflow has no %s job", ciForeignJob)
	}
	download := func(j *ciWorkflowJob) int {
		for i, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "actions/download-artifact@") {
				return i
			}
		}
		t.Fatal("the foreign job has no download step to plant on")
		return -1
	}
	foreignRun := func(j *ciWorkflowJob) int {
		for i, s := range j.Steps {
			if strings.HasPrefix(s.Run, "bash scripts/ci.sh portable-foreign") {
				return i
			}
		}
		t.Fatal("the foreign job has no portable-foreign step to plant on")
		return -1
	}
	mutants := []struct {
		name string
		do   func(j *ciWorkflowJob)
	}{
		{"needs dropped", func(j *ciWorkflowJob) { j.Needs = "" }},
		{"needs the wrong job", func(j *ciWorkflowJob) { j.Needs = "lint" }},
		{"runner moved to ubuntu-latest", func(j *ciWorkflowJob) { j.RunsOn = ciLinux }},
		{"runner typo", func(j *ciWorkflowJob) { j.RunsOn = "ubuntu-24.04-arm64" }},
		{"time limit changed", func(j *ciWorkflowJob) { j.TimeoutMinutes = "20" }},
		{"display name added", func(j *ciWorkflowJob) { j.Name = "portable-foreign" }},
		{"checkout persists credentials", func(j *ciWorkflowJob) { j.Steps[0].With = nil }},
		{"a matrix entry added", func(j *ciWorkflowJob) {
			j.Strategy.Matrix.Include = append(j.Strategy.Matrix.Include, ciWorkflowEntry{Job: ciForeignJob, OS: ciArm, Minutes: 30})
		}},
		{"download action unpinned", func(j *ciWorkflowJob) { j.Steps[download(j)].Uses = "actions/download-artifact@v4" }},
		{"download with name changed", func(j *ciWorkflowJob) {
			s := j.Steps[download(j)]
			s.With["name"] = "other"
			j.Steps[download(j)] = s
		}},
		{"download continue-on-error", func(j *ciWorkflowJob) { j.Steps[download(j)].ContinueOnError = true }},
		{"download if skipped", func(j *ciWorkflowJob) { j.Steps[download(j)].If = "false" }},
		// The downloaded artifact must stay outside the checkout, the same rule the recording side
		// has: inside it, the foreign build stamps <rev>+dirty and every replay refuses.
		{"download path back in the workspace", func(j *ciWorkflowJob) {
			s := j.Steps[download(j)]
			s.With["path"] = "${{ github.workspace }}/" + ciArtifact
			j.Steps[download(j)] = s
		}},
		{"foreign run artifact back in the workspace", func(j *ciWorkflowJob) {
			j.Steps[foreignRun(j)].Run = "bash scripts/ci.sh portable-foreign ${{ github.workspace }}/" + ciArtifact
		}},
		{"foreign run swallows the failure", func(j *ciWorkflowJob) {
			j.Steps[foreignRun(j)].Run = "bash scripts/ci.sh portable-foreign " + ciArtifactPath + " || true"
		}},
		{"foreign run before the download", func(j *ciWorkflowJob) {
			i, k := foreignRun(j), download(j)
			j.Steps[i], j.Steps[k] = j.Steps[k], j.Steps[i]
		}},
		{"foreign run uses portable", func(j *ciWorkflowJob) {
			j.Steps[foreignRun(j)].Run = "bash scripts/ci.sh portable"
		}},
		{"foreign job uploads too", func(j *ciWorkflowJob) {
			j.Steps = append(j.Steps, j.Steps[download(j)])
			j.Steps[len(j.Steps)-1].Uses = ciUploadArtifact
		}},
	}
	if p := checkCIForeignJob(t, ciForeignJob, j); len(p) != 0 {
		t.Fatalf("positive control: the foreign job fails: %q", p)
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			c := j
			c.Steps = append(c.Steps[:0:0], j.Steps...)
			for i := range c.Steps {
				c.Steps[i].With = maps.Clone(c.Steps[i].With)
				c.Steps[i].Env = maps.Clone(c.Steps[i].Env)
			}
			m.do(&c)
			if p := checkCIForeignJob(t, ciForeignJob, c); len(p) == 0 {
				t.Errorf("%s planted and the check passed", m.name)
			}
		})
	}
}
