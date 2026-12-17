package codecheck

// The daily macOS workflow, .github/workflows/macos-daily.yml, read through the same YAML
// parser as ci.yml (ciworkflow_test.go): a file GitHub cannot parse runs no job at all, which no
// line-wise check can see. The workflow is not gating: it starts once a day and by hand, never on
// a push or a pull request, runs `ci.sh test`, `quickstart` and `portable` on macos-latest under
// one time limit, and has a ubuntu-latest watchdog that cancels the run if the macOS job is still
// queued after its wait (it alone may write, to cancel). The watchdog needs the linux job, so
// its wait starts when the macOS job can be queued, not at run start. The macOS job carries
// job-level continue-on-error: true, so a macOS job that ran and failed leaves the run green
// (GitHub emails the owner when a run ends as failed): the job's own conclusion is the finding. A
// day with no hosted macOS runner still ends the run as failed: GitHub cancels the unacquired job
// itself, with a failure annotation, which continue-on-error does not cover (2026-12-17). The steps carry no continue-on-error, so a failed download or ci.sh
// step still fails the job. Every key the file may hold is a field
// below (KnownFields), `on:` is a struct so an unknown trigger is a decode error, and the two
// shell scripts are pinned byte for byte and also run against a fake gh. TestMacOSDailyMutants
// plants one wrong line of the real file per check, so a check that reads a field no line can
// move fails, and TestMacOSDailyStepKeys plants the step-level key on every step of every job.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const macosDailyPath = "../../.github/workflows/macos-daily.yml"

// The workflow's pinned shape. The action SHAs are ci.yml's: one bump moves both files.
const (
	macosDailyName                   = "macos-daily"                   // the workflow's display name
	macosDailyCron                   = "17 6 * * *"                    // once a day, 06:17 UTC
	macosDailyTimeoutMinutes         = 120                             // the macOS job's time limit
	macosDailyLinuxTimeoutMinutes    = 30                              // the linux job's time limit
	macosDailyWatchdogTimeoutMinutes = 30                              // the watchdog job's time limit
	macosDailyWaitSeconds            = "1200"                          // the watchdog's wait before it cancels
	macosDailyConcurrencyGroup       = "macos-daily-${{ github.ref }}" // one group per ref
	macosDailyCheckout               = "actions/checkout@34e114876b0b11c390a56381ad16ebd13914f8d5"
	macosDailySetupGo                = "actions/setup-go@d35c59abb061a4a6fb18e82ac0862c26744d6ab5"
	macosDailyUploadArtifact         = "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02"   // v4.6.2
	macosDailyDownloadArtifact       = "actions/download-artifact@d3f86a106a0bac45b974a628896c90dbdf5c8093" // v4.3.0
	macosDailySetupGoVersion         = "${{ steps.gover.outputs.version }}"
	macosDailyGitHubToken            = "${{ github.token }}"
	macosDailyLinuxJob               = "linux"
	macosDailyMacOSJob               = "macos"
	macosDailyWatchdogJob            = "watchdog"
	macosDailyJobSteps               = 7 // checkout, toolchain, setup-go, download, test, quickstart, portable-foreign
	macosDailyLinuxJobSteps          = 5 // checkout, toolchain, setup-go, portable, upload
	macosDailyWatchdogSteps          = 1
	macosDailyCancelPath             = "/cancel"
	macosDailyArtifact               = "portable-artifact" // the artifact's name
	// macosDailyArtifactPath is where the recording is written and downloaded: under runner.temp,
	// outside the checkout, so an untracked file cannot make the build stamp <rev>+dirty.
	macosDailyArtifactPath = "${{ runner.temp }}/" + macosDailyArtifact
	macosDailyPortableRun  = "bash scripts/ci.sh portable"
	macosDailyForeignRun   = "bash scripts/ci.sh portable-foreign " + macosDailyArtifactPath
)

// macosDailyArtifactEnv is the linux job's portable step environment: it keeps the recording for
// the upload step.
var macosDailyArtifactEnv = map[string]string{"MANGOSIM_PORTABLE_ARTIFACT": macosDailyArtifactPath}

// macosDailyUploadWith is the linux job's upload inputs; if-no-files-found: error makes a dropped
// environment fail the run instead of shipping an empty artifact.
var macosDailyUploadWith = map[string]string{"name": macosDailyArtifact, "path": macosDailyArtifactPath, "if-no-files-found": "error"}

// macosDailyDownloadWith is the macOS job's download inputs.
var macosDailyDownloadWith = map[string]string{"name": macosDailyArtifact, "path": macosDailyArtifactPath}

// macosDailyCheckoutWith is the checkout's only input: the token is not persisted in .git/config.
var macosDailyCheckoutWith = map[string]string{"persist-credentials": "false"}

// macosDailySetupGoWith is setup-go's only input: the version the toolchain step read.
var macosDailySetupGoWith = map[string]string{"go-version": macosDailySetupGoVersion}

// macosDailyWatchdogEnv is the watchdog step's only environment.
var macosDailyWatchdogEnv = map[string]string{
	"GH_TOKEN":     macosDailyGitHubToken,
	"WAIT_SECONDS": macosDailyWaitSeconds,
}

// macosDailyToolchainRun is the Go version step, byte for byte. It fails on an empty version,
// so a go.mod without a toolchain line cannot silently run the runner's Go.
const macosDailyToolchainRun = `version=$(sed -n 's/^toolchain go//p' go.mod)
if [ -z "$version" ]; then
  echo "go.mod has no toolchain line; refusing to use the runner's Go" >&2
  exit 1
fi
echo "version=$version" >> "$GITHUB_OUTPUT"
`

// macosDailyWatchdogRun is the watchdog step, byte for byte. Every gh call retries three times and
// prints only a successful attempt's output, so a failed attempt's error body never reaches the
// caller's `head -n 1`; an empty state keeps polling rather than ending the wait early; after the
// wait it cancels the real run.
const macosDailyWatchdogRun = `set -euo pipefail
deadline=$(( $(date +%s) + WAIT_SECONDS ))
jobs_url="repos/${GITHUB_REPOSITORY}/actions/runs/${GITHUB_RUN_ID}/jobs"
gh_api() {
  local tries=0 out
  # Capture each attempt: a failed gh api prints the API's JSON error body to
  # stdout, and letting it reach the caller's head -n 1 closes that pipe (the
  # retries then die with SIGPIPE) or glues the body to the next try's state.
  # Print only a successful attempt's output.
  until out=$(gh api "$@"); do
    tries=$((tries + 1))
    if [ "$tries" -ge 3 ]; then
      echo "gh api failed after ${tries} tries: $*" >&2
      return 1
    fi
    sleep 2
  done
  printf '%s\n' "$out"
}
macos_state() {
  gh_api "$jobs_url" --jq '.jobs[] | select(.name == "macos") | .status' | head -n 1
}
while [ "$(date +%s)" -lt "$deadline" ]; do
  state=$(macos_state)
  case "$state" in
    queued|waiting|pending|requested) sleep 30 ;;
    "") sleep 30 ;; # not visible yet: keep polling, do not stop early
    *) echo "macOS job is ${state}; nothing to cancel"; exit 0 ;;
  esac
done
state=$(macos_state)
case "$state" in
  queued|waiting|pending|requested)
    echo "macOS job still ${state} after ${WAIT_SECONDS}s; cancelling run ${GITHUB_RUN_ID}"
    gh_api --method POST "repos/${GITHUB_REPOSITORY}/actions/runs/${GITHUB_RUN_ID}/cancel"
    ;;
  *) echo "macOS job is ${state:-not visible}; nothing to cancel" ;;
esac
`

// macosDailyWorkflow is the whole of the workflow file.
type macosDailyWorkflow struct {
	Name        string                   `yaml:"name"`        // the workflow's display name
	On          macosDailyOn             `yaml:"on"`          // the triggers, as a struct so an unknown one is a decode error
	Permissions map[string]string        `yaml:"permissions"` // the token's scopes
	Concurrency macosDailyConcurrency    `yaml:"concurrency"` // one group per ref, the newer run replaces
	Jobs        map[string]macosDailyJob `yaml:"jobs"`        // by job id
}

// macosDailyOn is the workflow's triggers. An unknown key is a decode error (KnownFields).
type macosDailyOn struct {
	Schedule         []macosDailySchedule `yaml:"schedule"`          // the daily cron
	WorkflowDispatch yaml.Node            `yaml:"workflow_dispatch"` // present (null) for a manual run; zero Kind means absent
}

// macosDailySchedule is one schedule entry.
type macosDailySchedule struct {
	Cron string `yaml:"cron"` // a five-field cron expression, UTC
}

// macosDailyConcurrency is the workflow's concurrency block.
type macosDailyConcurrency struct {
	Group            string `yaml:"group"`              // the key a newer run replaces
	CancelInProgress bool   `yaml:"cancel-in-progress"` // the older run is cancelled
}

// macosDailyJob is one job of the workflow.
type macosDailyJob struct {
	Name           string            `yaml:"name"`            // the job's display name; empty means the id
	RunsOn         string            `yaml:"runs-on"`         // the runner label
	TimeoutMinutes int               `yaml:"timeout-minutes"` // the job's time limit, minutes
	Needs          string            `yaml:"needs"`           // the job id this job waits for
	Permissions    map[string]string `yaml:"permissions"`     // the token's scopes, nil to inherit
	// ContinueOnError is the job-level continue-on-error; nil when absent, which GitHub reads as
	// false, so a failed job fails the run.
	ContinueOnError *bool            `yaml:"continue-on-error"`
	Steps           []macosDailyStep `yaml:"steps"` // in order
}

// macosDailyStep is one step of a job.
type macosDailyStep struct {
	Name string            `yaml:"name"` // the display name
	ID   string            `yaml:"id"`   // the id later steps read outputs by
	Uses string            `yaml:"uses"` // an action, owner/repo@ref
	Run  string            `yaml:"run"`  // a shell script
	Env  map[string]string `yaml:"env"`  // environment variables
	With map[string]string `yaml:"with"` // the action's inputs
}

// macosDailyTryDecode parses the workflow with every key known and refuses a second document.
func macosDailyTryDecode(b []byte) (macosDailyWorkflow, error) {
	var w macosDailyWorkflow
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&w); err != nil {
		return w, err
	}
	var extra any
	switch err := dec.Decode(&extra); {
	case err == io.EOF:
		return w, nil
	case err != nil:
		return w, fmt.Errorf("a second YAML document: %w", err)
	default:
		return w, fmt.Errorf("a second YAML document (GitHub reads only the first)")
	}
}

// macosDailyDecode parses the workflow, failing the test on a decode error.
func macosDailyDecode(t *testing.T, b []byte) macosDailyWorkflow {
	t.Helper()
	w, err := macosDailyTryDecode(b)
	if err != nil {
		t.Fatalf("%s does not parse as the workflow (GitHub would run no job): %v", macosDailyPath, err)
	}
	return w
}

// macosDailyIsDailyCron reports whether a five-field cron expression runs once a day: a fixed
// minute and hour, and any day of the month, month and day of the week.
func macosDailyIsDailyCron(cron string) bool {
	f := strings.Fields(cron)
	if len(f) != 5 || f[2] != "*" || f[3] != "*" || f[4] != "*" {
		return false
	}
	for _, part := range f[:2] {
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// macosDailyCoE names a job-level continue-on-error value the way the problems do: absent (the
// value GitHub gives a job without the key), true or false.
func macosDailyCoE(b *bool) string {
	if b == nil {
		return "absent"
	}
	if *b {
		return "true"
	}
	return "false"
}

// TestMacOSDailyWorkflow parses the workflow and checks the parsed tree; the unplanted file is
// its own positive control.
func TestMacOSDailyWorkflow(t *testing.T) {
	b, err := os.ReadFile(macosDailyPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range macosDailyProblems(b) {
		t.Error(p)
	}
}

// macosDailyProblems returns every way the file is refused: a decode error, a shape problem, or
// a secrets reference in the raw text.
func macosDailyProblems(b []byte) (problems []string) {
	w, err := macosDailyTryDecode(b)
	if err != nil {
		return []string{err.Error()}
	}
	return append(checkMacOSDaily(w), checkMacOSDailyText(b)...)
}

// checkMacOSDailyText refuses a secrets reference anywhere in the file: the workflow must run on
// the public token alone.
func checkMacOSDailyText(b []byte) (problems []string) {
	if bytes.Contains(b, []byte("secrets.")) {
		problems = append(problems, "the workflow references secrets.; it must use only the public token")
	}
	return problems
}

// checkMacOSDaily returns the ways the workflow differs from the pinned shape.
func checkMacOSDaily(w macosDailyWorkflow) (problems []string) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if w.Name != macosDailyName {
		bad("name: %q, want %q", w.Name, macosDailyName)
	}
	// Only the daily schedule and a manual run: a push or pull_request trigger would make it
	// gate, which it must not. Unknown triggers are decode errors (macosDailyOn).
	if len(w.On.Schedule) != 1 {
		bad("on.schedule: %v, want exactly one cron entry", w.On.Schedule)
	} else if cron := w.On.Schedule[0].Cron; cron != macosDailyCron || !macosDailyIsDailyCron(cron) {
		bad("on.schedule[0].cron: %q, want %q (once a day)", cron, macosDailyCron)
	}
	if w.On.WorkflowDispatch.Kind == 0 {
		bad("on: no workflow_dispatch trigger")
	}
	if want := map[string]string{"contents": "read"}; !reflect.DeepEqual(w.Permissions, want) {
		bad("permissions: %v, want %v", w.Permissions, want)
	}
	if w.Concurrency.Group != macosDailyConcurrencyGroup || !w.Concurrency.CancelInProgress {
		bad("concurrency: %+v, want group %q and cancel-in-progress: true", w.Concurrency, macosDailyConcurrencyGroup)
	}
	jobs := make([]string, 0, len(w.Jobs))
	for id := range w.Jobs {
		jobs = append(jobs, id)
	}
	slices.Sort(jobs)
	if want := []string{macosDailyLinuxJob, macosDailyMacOSJob, macosDailyWatchdogJob}; !reflect.DeepEqual(jobs, want) {
		bad("jobs: %q, want exactly %q", jobs, want)
	}
	for id, j := range w.Jobs {
		switch id {
		case macosDailyLinuxJob:
			problems = append(problems, checkMacOSDailyLinuxJob(j)...)
		case macosDailyMacOSJob:
			problems = append(problems, checkMacOSDailyMacOSJob(j)...)
		case macosDailyWatchdogJob:
			problems = append(problems, checkMacOSDailyWatchdog(j)...)
		}
	}
	return problems
}

// checkMacOSDailyStepCommon returns the ways a step breaks a rule that holds for every step: a
// step is either an action or a script, never both.
func checkMacOSDailyStepCommon(job string, i int, s macosDailyStep) (problems []string) {
	if s.Uses != "" && s.Run != "" {
		problems = append(problems, fmt.Sprintf("job %s step %d: has both uses %q and run %q, want one", job, i, s.Uses, s.Run))
	}
	return problems
}

// checkMacOSDailyMacOSJob returns the ways the macOS job differs from the pinned shape: it waits
// for the linux job, then runs test, quickstart and portable-foreign on macos-latest under one
// time limit, after a pinned checkout, setup-go and the artifact download.
func checkMacOSDailyMacOSJob(j macosDailyJob) (problems []string) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	// The watchdog selects this job by the id `macos` (its .name in the API is the id when no
	// display name is set), so a display name would hide it.
	if j.Name != "" {
		bad("job %s: display name %q, want none (the watchdog selects the job by its id)", macosDailyMacOSJob, j.Name)
	}
	if j.Needs != macosDailyLinuxJob {
		bad("job %s: needs %q, want %s (the artifact's producer)", macosDailyMacOSJob, j.Needs, macosDailyLinuxJob)
	}
	if j.RunsOn != "macos-latest" {
		bad("job %s: runs-on %q, want macos-latest", macosDailyMacOSJob, j.RunsOn)
	}
	if j.TimeoutMinutes != macosDailyTimeoutMinutes {
		bad("job %s: timeout-minutes %d, want %d", macosDailyMacOSJob, j.TimeoutMinutes, macosDailyTimeoutMinutes)
	}
	// A macOS job that ran and failed must not fail the run: GitHub emails the owner when a run
	// ends as failed. (A job no hosted runner acquired fails the run anyway: GitHub cancels it with
	// a failure annotation, which this key does not cover.) The job's own
	// conclusion stays the finding (the file's header comment), and the steps keep no
	// continue-on-error, so a failed download or ci.sh step still fails this job.
	if j.ContinueOnError == nil || !*j.ContinueOnError {
		bad("job %s: continue-on-error %s, want exactly true (a macOS job that ran and failed must leave the run green)", macosDailyMacOSJob, macosDailyCoE(j.ContinueOnError))
	}
	if len(j.Permissions) != 0 {
		bad("job %s: permissions %v, want none (it inherits the read-only workflow token)", macosDailyMacOSJob, j.Permissions)
	}
	if len(j.Steps) != macosDailyJobSteps {
		bad("job %s: %d steps, want %d (checkout, toolchain, setup-go, download, test, quickstart, portable-foreign)", macosDailyMacOSJob, len(j.Steps), macosDailyJobSteps)
		return problems
	}
	for i, s := range j.Steps {
		problems = append(problems, checkMacOSDailyStepCommon(macosDailyMacOSJob, i, s)...)
	}
	if s := j.Steps[0]; s.Uses != macosDailyCheckout {
		bad("job %s step 0: uses %q, want the pinned checkout %q", macosDailyMacOSJob, s.Uses, macosDailyCheckout)
	}
	if s := j.Steps[1]; s.ID != "gover" || s.Run != macosDailyToolchainRun {
		bad("job %s step 1: id %q, run %q, want id gover and the go.mod toolchain line read into $GITHUB_OUTPUT, failing on an empty version", macosDailyMacOSJob, s.ID, s.Run)
	}
	if s := j.Steps[2]; s.Uses != macosDailySetupGo {
		bad("job %s step 2: uses %q, want the pinned setup-go %q", macosDailyMacOSJob, s.Uses, macosDailySetupGo)
	}
	if s := j.Steps[3]; s.Uses != macosDailyDownloadArtifact {
		bad("job %s step 3: uses %q, want the pinned download %q", macosDailyMacOSJob, s.Uses, macosDailyDownloadArtifact)
	}
	for i, want := range []string{"bash scripts/ci.sh test", "bash scripts/ci.sh quickstart", macosDailyForeignRun} {
		if got := j.Steps[4+i].Run; got != want {
			bad("job %s step %d: run %q, want %q", macosDailyMacOSJob, 4+i, got, want)
		}
	}
	// Pin every step's inputs and environment: a new with: or env: key fails the test.
	for i, s := range j.Steps {
		var wantWith map[string]string
		switch i {
		case 0:
			wantWith = macosDailyCheckoutWith
		case 2:
			wantWith = macosDailySetupGoWith
		case 3:
			wantWith = macosDailyDownloadWith
		}
		if !reflect.DeepEqual(s.With, wantWith) {
			bad("job %s step %d: with %v, want %v", macosDailyMacOSJob, i, s.With, wantWith)
		}
		if len(s.Env) != 0 {
			bad("job %s step %d: env %v, want none", macosDailyMacOSJob, i, s.Env)
		}
	}
	for i, s := range j.Steps {
		if s.Uses != "" && s.Uses != macosDailyCheckout && s.Uses != macosDailySetupGo && s.Uses != macosDailyDownloadArtifact {
			bad("job %s step %d: uses %q, want only the pinned checkout, setup-go and download", macosDailyMacOSJob, i, s.Uses)
		}
	}
	return problems
}

// checkMacOSDailyLinuxJob returns the ways the linux job differs from the pinned shape: it records
// the portable corpus on ubuntu-latest under one time limit and uploads the recording for the
// macOS job.
func checkMacOSDailyLinuxJob(j macosDailyJob) (problems []string) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if j.Name != "" {
		bad("job %s: display name %q, want none", macosDailyLinuxJob, j.Name)
	}
	if j.Needs != "" {
		bad("job %s: needs %q, want none (it records first)", macosDailyLinuxJob, j.Needs)
	}
	if j.RunsOn != "ubuntu-latest" {
		bad("job %s: runs-on %q, want ubuntu-latest", macosDailyLinuxJob, j.RunsOn)
	}
	if j.TimeoutMinutes != macosDailyLinuxTimeoutMinutes {
		bad("job %s: timeout-minutes %d, want %d", macosDailyLinuxJob, j.TimeoutMinutes, macosDailyLinuxTimeoutMinutes)
	}
	if len(j.Permissions) != 0 {
		bad("job %s: permissions %v, want none (it inherits the read-only workflow token)", macosDailyLinuxJob, j.Permissions)
	}
	if j.ContinueOnError != nil {
		bad("job %s: continue-on-error %s, want none (a failed linux job is a break in this repository, which the run must report)", macosDailyLinuxJob, macosDailyCoE(j.ContinueOnError))
	}
	if len(j.Steps) != macosDailyLinuxJobSteps {
		bad("job %s: %d steps, want %d (checkout, toolchain, setup-go, portable, upload)", macosDailyLinuxJob, len(j.Steps), macosDailyLinuxJobSteps)
		return problems
	}
	for i, s := range j.Steps {
		problems = append(problems, checkMacOSDailyStepCommon(macosDailyLinuxJob, i, s)...)
	}
	if s := j.Steps[0]; s.Uses != macosDailyCheckout {
		bad("job %s step 0: uses %q, want the pinned checkout %q", macosDailyLinuxJob, s.Uses, macosDailyCheckout)
	}
	if s := j.Steps[1]; s.ID != "gover" || s.Run != macosDailyToolchainRun {
		bad("job %s step 1: id %q, run %q, want id gover and the go.mod toolchain line read into $GITHUB_OUTPUT, failing on an empty version", macosDailyLinuxJob, s.ID, s.Run)
	}
	if s := j.Steps[2]; s.Uses != macosDailySetupGo {
		bad("job %s step 2: uses %q, want the pinned setup-go %q", macosDailyLinuxJob, s.Uses, macosDailySetupGo)
	}
	if s := j.Steps[3]; s.Run != macosDailyPortableRun {
		bad("job %s step 3: run %q, want %q", macosDailyLinuxJob, s.Run, macosDailyPortableRun)
	}
	if s := j.Steps[4]; s.Uses != macosDailyUploadArtifact {
		bad("job %s step 4: uses %q, want the pinned upload %q", macosDailyLinuxJob, s.Uses, macosDailyUploadArtifact)
	}
	for i, s := range j.Steps {
		var wantWith map[string]string
		switch i {
		case 0:
			wantWith = macosDailyCheckoutWith
		case 2:
			wantWith = macosDailySetupGoWith
		case 4:
			wantWith = macosDailyUploadWith
		}
		if !reflect.DeepEqual(s.With, wantWith) {
			bad("job %s step %d: with %v, want %v", macosDailyLinuxJob, i, s.With, wantWith)
		}
		var wantEnv map[string]string
		if i == 3 {
			wantEnv = macosDailyArtifactEnv
		}
		if !reflect.DeepEqual(s.Env, wantEnv) {
			bad("job %s step %d: env %v, want %v", macosDailyLinuxJob, i, s.Env, wantEnv)
		}
	}
	for i, s := range j.Steps {
		if s.Uses != "" && s.Uses != macosDailyCheckout && s.Uses != macosDailySetupGo && s.Uses != macosDailyUploadArtifact {
			bad("job %s step %d: uses %q, want only the pinned checkout, setup-go and upload", macosDailyLinuxJob, i, s.Uses)
		}
	}
	return problems
}

// checkMacOSDailyWatchdog returns the ways the watchdog job differs from the pinned shape: one
// ubuntu-latest job that may write only actions, waits the pinned time, and cancels the run when
// the macOS job is still queued. Its script is pinned byte for byte and also run in
// TestMacOSDailyWatchdogScript.
func checkMacOSDailyWatchdog(j macosDailyJob) (problems []string) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	// needs: linux is the watchdog's clock: the 1200 s window starts when the linux job finishes,
	// which is the first moment the macOS job can be queued (macos itself needs linux). Without
	// it the window starts at run start and would cancel a healthy run whose linux job alone
	// takes longer than the wait.
	if j.Needs != macosDailyLinuxJob {
		bad("job %s: needs %q, want %s (the wait starts when the macOS job can queue, not at run start)", macosDailyWatchdogJob, j.Needs, macosDailyLinuxJob)
	}
	if j.RunsOn != "ubuntu-latest" {
		bad("job %s: runs-on %q, want ubuntu-latest", macosDailyWatchdogJob, j.RunsOn)
	}
	if j.TimeoutMinutes != macosDailyWatchdogTimeoutMinutes {
		bad("job %s: timeout-minutes %d, want %d", macosDailyWatchdogJob, j.TimeoutMinutes, macosDailyWatchdogTimeoutMinutes)
	}
	if want := map[string]string{"actions": "write"}; !reflect.DeepEqual(j.Permissions, want) {
		bad("job %s: permissions %v, want exactly %v (it cancels the run and writes nothing else)", macosDailyWatchdogJob, j.Permissions, want)
	}
	if j.ContinueOnError != nil {
		bad("job %s: continue-on-error %s, want none (a failed watchdog must fail the run: its cancel may not have fired)", macosDailyWatchdogJob, macosDailyCoE(j.ContinueOnError))
	}
	if len(j.Steps) != macosDailyWatchdogSteps {
		bad("job %s: %d steps, want %d", macosDailyWatchdogJob, len(j.Steps), macosDailyWatchdogSteps)
		return problems
	}
	s := j.Steps[0]
	problems = append(problems, checkMacOSDailyStepCommon(macosDailyWatchdogJob, 0, s)...)
	if !reflect.DeepEqual(s.Env, macosDailyWatchdogEnv) {
		bad("job %s step 0: env %v, want exactly %v", macosDailyWatchdogJob, s.Env, macosDailyWatchdogEnv)
	}
	if len(s.With) != 0 {
		bad("job %s step 0: with %v, want none", macosDailyWatchdogJob, s.With)
	}
	if s.Uses != "" {
		bad("job %s step 0: uses %q, want a run step", macosDailyWatchdogJob, s.Uses)
	}
	if s.Run != macosDailyWatchdogRun {
		bad("job %s step 0: run differs from the pinned script (want exactly the %d-byte script; got %d bytes)", macosDailyWatchdogJob, len(macosDailyWatchdogRun), len(s.Run))
	}
	return problems
}

// TestMacOSDailyMutants plants one wrong line of the real file at a time and requires a refusal.
// The unplanted file is the positive control, and a replacement that matched nothing fails, so
// no mutant is vacuous.
func TestMacOSDailyMutants(t *testing.T) {
	b, err := os.ReadFile(macosDailyPath)
	if err != nil {
		t.Fatal(err)
	}
	if p := macosDailyProblems(b); len(p) != 0 {
		t.Fatalf("positive control: the workflow itself fails: %q", p)
	}
	mutants := []struct {
		name       string
		old        string
		new        string
		appendText string // appended after the replacement, for a second document
	}{
		{"schedule line removed", "  schedule:\n    - cron: '17 6 * * *' # once a day, 06:17 UTC; GitHub's schedule is always UTC\n", "", ""},
		{"schedule not daily", "- cron: '17 6 * * *'", "- cron: '17 6 * * 1'", ""},
		{"workflow_dispatch removed", "  workflow_dispatch: # a manual run, for the release checklist's first real run\n", "", ""},
		{"push trigger added", "on:\n", "on:\n  push:\n", ""},
		{"pull_request trigger added", "on:\n", "on:\n  pull_request:\n", ""},
		{"unknown trigger key", "on:\n", "on:\n  repository_dispatch:\n", ""},
		{"macOS time limit changed", "    timeout-minutes: 120\n", "    timeout-minutes: 60\n", ""},
		{"macOS time limit removed", "    timeout-minutes: 120\n", "", ""},
		// A macOS job that ran and failed must leave the run green: GitHub emails the owner when a
		// run ends as failed. The key
		// is the job's alone: the steps keep none, and the other two jobs must report their own
		// failures.
		{"macOS job continue-on-error removed", "    continue-on-error: true\n", "", ""},
		{"macOS job continue-on-error false", "    continue-on-error: true\n", "    continue-on-error: false\n", ""},
		{"macOS job continue-on-error moved to a step", "    continue-on-error: true\n    steps:\n      - uses: " + macosDailyCheckout + " # v4.3.1\n", "    steps:\n      - uses: " + macosDailyCheckout + " # v4.3.1\n        continue-on-error: true\n", ""},
		{"linux job gets continue-on-error", "  linux:\n", "  linux:\n    continue-on-error: true\n", ""},
		{"watchdog job gets continue-on-error", "  watchdog:\n", "  watchdog:\n    continue-on-error: true\n", ""},
		{"watchdog wait changed", `WAIT_SECONDS: "1200"`, `WAIT_SECONDS: "600"`, ""},
		{"watchdog wait removed", "          WAIT_SECONDS: \"1200\"\n", "", ""},
		{"watchdog may read only", "      actions: write", "      actions: read", ""},
		{"workflow token may write", "  contents: read", "  contents: write", ""},
		{"checkout unpinned", macosDailyCheckout, "actions/checkout@v4", ""},
		{"checkout persists credentials", "          persist-credentials: false\n", "", ""},
		{"ci.sh job changed", "bash scripts/ci.sh portable", "bash scripts/ci.sh lint", ""},
		{"linux job renamed", "  linux:\n", "  linux2:\n", ""},
		{"macOS needs dropped", "    needs: linux\n", "", ""},
		{"watchdog needs dropped", "    # needs: linux is the clock: the 1200 s window starts when the linux job finishes, the first\n    # moment the macOS job can be queued (macos itself needs linux). Started at run start it would\n    # cancel a healthy run whose linux job alone takes longer than the wait.\n    needs: linux\n", "", ""},
		{"watchdog needs another job", "    needs: linux\n    runs-on: ubuntu-latest\n    # The wait plus one poll interval and the API calls.\n", "    needs: macos\n    runs-on: ubuntu-latest\n    # The wait plus one poll interval and the API calls.\n", ""},
		{"download unpinned", macosDailyDownloadArtifact, "actions/download-artifact@v4", ""},
		{"upload unpinned", macosDailyUploadArtifact, "actions/upload-artifact@v4", ""},
		{"upload tolerates no files", "          if-no-files-found: error\n", "          if-no-files-found: warn\n", ""},
		{"portable artifact env dropped", "          MANGOSIM_PORTABLE_ARTIFACT: ${{ runner.temp }}/portable-artifact\n", "", ""},
		// The artifact must stay outside the checkout: a file inside it makes the build stamp
		// <rev>+dirty, and replay then refuses the trace.
		{"portable artifact env back in the workspace", "          MANGOSIM_PORTABLE_ARTIFACT: ${{ runner.temp }}/portable-artifact\n", "          MANGOSIM_PORTABLE_ARTIFACT: ${{ github.workspace }}/portable-artifact\n", ""},
		{"upload path back in the workspace", "          name: portable-artifact\n          path: ${{ runner.temp }}/portable-artifact\n          if-no-files-found: error\n", "          name: portable-artifact\n          path: ${{ github.workspace }}/portable-artifact\n          if-no-files-found: error\n", ""},
		{"macOS runs portable instead of the foreign replay", macosDailyForeignRun, "bash scripts/ci.sh portable", ""},
		{"foreign run artifact back in the workspace", macosDailyForeignRun, "bash scripts/ci.sh portable-foreign ${{ github.workspace }}/portable-artifact", ""},
		{"download path changed", "          name: portable-artifact\n          path: ${{ runner.temp }}/portable-artifact\n      - name: ci.sh test\n", "          name: portable-artifact\n          path: elsewhere\n      - name: ci.sh test\n", ""},
		{"download path back in the workspace", "          name: portable-artifact\n          path: ${{ runner.temp }}/portable-artifact\n      - name: ci.sh test\n", "          name: portable-artifact\n          path: ${{ github.workspace }}/portable-artifact\n      - name: ci.sh test\n", ""},
		{"download ignores its failure", "      - uses: " + macosDailyDownloadArtifact + " # v4.3.0\n        with:\n", "      - uses: " + macosDailyDownloadArtifact + " # v4.3.0\n        continue-on-error: true\n        with:\n", ""},
		{"concurrency no longer cancels", "  cancel-in-progress: true", "  cancel-in-progress: false", ""},
		{"concurrency group unscoped", "group: macos-daily-${{ github.ref }}", "group: macos-daily", ""},
		{"macOS job display name", "  macos:\n    # The job id", "  macos:\n    name: macOS\n    # The job id", ""},
		{"step with uses and run", "      - uses: " + macosDailyCheckout + " # v4.3.1\n", "      - uses: " + macosDailyCheckout + " # v4.3.1\n        run: echo hi\n", ""},
		{"extra with key", "          persist-credentials: false\n", "          persist-credentials: false\n          token: x\n", ""},
		{"extra env key", "          WAIT_SECONDS: \"1200\"\n", "          WAIT_SECONDS: \"1200\"\n          EXTRA: \"1\"\n", ""},
		{"secret in with", "          persist-credentials: false\n", "          persist-credentials: false\n          token: ${{ secrets.TOKEN }}\n", ""},
		{"second YAML document", "", "", "\n---\nname: second\n"},
		{"toolchain guard removed", "          if [ -z \"$version\" ]; then\n            echo \"go.mod has no toolchain line; refusing to use the runner's Go\" >&2\n            exit 1\n          fi\n", "", ""},
		{"watchdog cancel call removed", "gh_api --method POST", "echo cancel", ""},
		{"retry leaks the failed attempt's output", `until out=$(gh api "$@"); do`, `until gh api "$@"; do`, ""},
		{"watchdog selects another job", `select(.name == "macos")`, `select(.name == "other")`, ""},
		{"watchdog wait replaced by 0", "deadline=$(( $(date +%s) + WAIT_SECONDS ))", "deadline=$(( $(date +%s) + 0 ))", ""},
		{"queued dropped from sleep arm", "queued|waiting|pending|requested) sleep 30 ;;", "waiting|pending|requested) sleep 30 ;;", ""},
		{"final case arm in_progress", "            queued|waiting|pending|requested)\n", "            in_progress)\n", ""},
		{"early exit 0", "set -euo pipefail\n", "set -euo pipefail\nexit 0\n", ""},
		{"cancel sent to run 0", "actions/runs/${GITHUB_RUN_ID}/cancel", "actions/runs/0/cancel", ""},
		{"sleep 300 in place of sleep 30", "queued|waiting|pending|requested) sleep 30 ;;", "queued|waiting|pending|requested) sleep 300 ;;", ""},
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			mutated := string(b)
			if m.old != "" {
				mutated = strings.Replace(mutated, m.old, m.new, 1)
				if mutated == string(b) {
					t.Fatalf("the planted text %q is not in %s", m.old, macosDailyPath)
				}
			}
			mutated += m.appendText
			if p := macosDailyProblems([]byte(mutated)); len(p) == 0 {
				t.Errorf("%s planted and the check passed", m.name)
			}
		})
	}
}

// TestMacOSDailyStepKeys plants step-level continue-on-error: true on every step of every job of
// the real file: the steps keep no continue-on-error of their own (a skipped or failure-tolerant
// download, ci.sh or watchdog step would report a red job green), and the step struct has no such
// field, so the plant is refused as an unknown key and the planted file cannot even be parsed.
// The unplanted file is the positive control, and the per-job step counts are the pinned ones, so
// a step the walk misses cannot quietly skip its plant.
func TestMacOSDailyStepKeys(t *testing.T) {
	b, err := os.ReadFile(macosDailyPath)
	if err != nil {
		t.Fatal(err)
	}
	if p := macosDailyProblems(b); len(p) != 0 {
		t.Fatalf("positive control: the workflow itself fails: %q", p)
	}
	lines := strings.Split(string(b), "\n")
	job, got := "", make(map[string]int, 3)
	for i, line := range lines {
		switch {
		case line == "  "+macosDailyLinuxJob+":", line == "  "+macosDailyMacOSJob+":", line == "  "+macosDailyWatchdogJob+":":
			job = strings.TrimSuffix(strings.TrimPrefix(line, "  "), ":")
		case strings.HasPrefix(line, "      - "): // a step's first line
			if job == "" {
				t.Fatalf("line %d: a step before any job: %q", i+1, line)
			}
			n := got[job]
			got[job] = n + 1
			t.Run(fmt.Sprintf("%s/step%d", job, n), func(t *testing.T) {
				// The step's own keys sit at eight spaces; the plant uses the same indent.
				mutated := append(append([]string{}, lines[:i+1]...), "        continue-on-error: true")
				mutated = append(mutated, lines[i+1:]...)
				p := macosDailyProblems([]byte(strings.Join(mutated, "\n")))
				if len(p) == 0 {
					t.Errorf("job %s step %d: continue-on-error planted and the check passed", job, n)
				} else if !strings.Contains(p[0], "continue-on-error") {
					t.Errorf("job %s step %d: the refusal names something else: %q", job, n, p[0])
				}
			})
		}
	}
	want := map[string]int{macosDailyLinuxJob: macosDailyLinuxJobSteps, macosDailyMacOSJob: macosDailyJobSteps, macosDailyWatchdogJob: macosDailyWatchdogSteps}
	for j, n := range want {
		if got[j] != n {
			t.Errorf("job %s: the walk found %d steps, want %d; a missed step skips its plant", j, got[j], n)
		}
	}
}

// TestMacOSDailyTextChecks is the negative control for the secrets rule: the real file is clean,
// and the same file with one secrets reference appended is refused.
func TestMacOSDailyTextChecks(t *testing.T) {
	b, err := os.ReadFile(macosDailyPath)
	if err != nil {
		t.Fatal(err)
	}
	if p := checkMacOSDailyText(b); len(p) != 0 {
		t.Fatalf("the workflow itself references secrets: %q", p)
	}
	if p := checkMacOSDailyText(append(b, []byte("\n# ${{ secrets.TOKEN }}\n")...)); len(p) == 0 {
		t.Error("a secrets reference appended to the workflow was not refused")
	}
}

// macosDailyStepRun reads a step's run script from the real workflow.
func macosDailyStepRun(t *testing.T, job string, step int) string {
	t.Helper()
	b, err := os.ReadFile(macosDailyPath)
	if err != nil {
		t.Fatal(err)
	}
	j, ok := macosDailyDecode(t, b).Jobs[job]
	if !ok || step >= len(j.Steps) {
		t.Fatalf("%s has no job %s step %d", macosDailyPath, job, step)
	}
	return j.Steps[step].Run
}

// macosDailyFakeGH is a fake gh: a GET consumes the next jobs.N response (FAIL exits 1 after
// writing a JSON error body to stdout with a trailing newline, FAILNL the same without one), and a
// POST is recorded in cancel.log.
const macosDailyFakeGH = `#!/usr/bin/env bash
set -u
dir="$FAKE_GH_DIR"
if [ "${1:-}" = "api" ]; then shift; fi
if [ "${1:-}" = "--method" ] && [ "${2:-}" = "POST" ]; then
  printf '%s\n' "$*" >> "$dir/cancel.log"
  exit 0
fi
n=$(cat "$dir/jobs.n" 2>/dev/null || echo 0)
n=$((n + 1))
printf '%s\n' "$n" > "$dir/jobs.n"
resp=$(cat "$dir/jobs.$n" 2>/dev/null || true)
case "$resp" in
  FAIL)
    printf '%s\n' '{"message":"Server Error"}'
    exit 1
    ;;
  FAILNL)
    printf '%s' '{"message":"Server Error"}'
    exit 1
    ;;
esac
printf '%s\n' "$resp"
exit 0
`

// macosDailyFakeDate advances one second per call, so the watchdog's wait is deterministic and
// costs no wall time. The first call returns 1001.
const macosDailyFakeDate = `#!/usr/bin/env bash
set -u
dir="$FAKE_GH_DIR"
n=$(cat "$dir/date.n" 2>/dev/null || echo 0)
n=$((n + 1))
printf '%s\n' "$n" > "$dir/date.n"
echo $((1000 + n))
`

// macosDailyFakeSleep returns at once, so the poll interval and the retry backoff cost no wall
// time; the fake date makes the number of polls independent of it.
const macosDailyFakeSleep = "#!/usr/bin/env bash\nexit 0\n"

// macosDailyRunWatchdog runs the script with bash against the fake commands and returns its exit
// code, combined output, the recorded cancel calls and the number of GET calls.
func macosDailyRunWatchdog(t *testing.T, script, waitSeconds string, responses []string) (rc int, output, cancel string, gets int) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"gh": macosDailyFakeGH, "date": macosDailyFakeDate, "sleep": macosDailyFakeSleep} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i, r := range responses {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("jobs.%d", i+1)), []byte(r+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scriptPath := filepath.Join(dir, "watchdog.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + dir,
		"FAKE_GH_DIR=" + dir,
		"GITHUB_REPOSITORY=owner/repo",
		"GITHUB_RUN_ID=12345",
		"WAIT_SECONDS=" + waitSeconds,
		"GH_TOKEN=token",
	}
	out, err := cmd.CombinedOutput()
	switch e := err.(type) {
	case nil:
	case *exec.ExitError:
		rc = e.ExitCode()
	default:
		t.Fatalf("run the watchdog: %v", err)
	}
	cancelBytes, err := os.ReadFile(filepath.Join(dir, "cancel.log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	getsBytes, err := os.ReadFile(filepath.Join(dir, "jobs.n"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	gets, _ = strconv.Atoi(strings.TrimSpace(string(getsBytes)))
	return rc, string(out), string(cancelBytes), gets
}

// TestMacOSDailyWatchdogScript runs the real watchdog script against a fake gh on PATH: the
// script's own behaviour, not a substring, is what the review's six edits would break.
func TestMacOSDailyWatchdogScript(t *testing.T) {
	script := macosDailyStepRun(t, macosDailyWatchdogJob, 0)
	cases := []struct {
		name       string
		wait       string
		responses  []string
		wantCancel bool
		wantGets   int
	}{
		// queued past the wait: the loop polls once, the final poll sees queued, cancel runs.
		{"queued past the wait cancels the real run", "2", []string{"queued", "queued"}, true, 2},
		{"in progress does not cancel", "0", []string{"in_progress"}, false, 1},
		{"completed does not cancel", "0", []string{"completed"}, false, 1},
		// not visible on the first poll: the loop must keep polling, not exit 0.
		{"not visible on the first poll keeps polling", "2", []string{"", "queued"}, true, 2},
		// one transient API failure: the retry consumes the second response, the step stays green.
		{"transient API failure retries", "0", []string{"FAIL", "in_progress"}, false, 2},
		// A failed attempt prints the API's JSON error body to stdout. With a trailing newline the
		// old wrapper's pipe to head -n 1 closed and the retries died with SIGPIPE; without one the
		// body was glued to the next try's queued and the run was never cancelled. Both shapes must
		// retry into queued and then cancel the stalled run.
		{"error body with a newline retries into queued and cancels", "2", []string{"FAIL", "queued", "queued"}, true, 3},
		{"error body without a newline retries into queued and cancels", "2", []string{"FAILNL", "queued", "queued"}, true, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc, output, cancel, gets := macosDailyRunWatchdog(t, script, c.wait, c.responses)
			if rc != 0 {
				t.Fatalf("exit %d, want 0; output:\n%s", rc, output)
			}
			if c.wantCancel {
				if !strings.Contains(cancel, "--method POST") || !strings.Contains(cancel, "repos/owner/repo/actions/runs/12345"+macosDailyCancelPath) {
					t.Errorf("cancel calls %q, want a POST to the real run %s", cancel, macosDailyCancelPath)
				}
			} else if cancel != "" {
				t.Errorf("cancel calls %q, want none", cancel)
			}
			if gets != c.wantGets {
				t.Errorf("%d gh GET calls, want %d", gets, c.wantGets)
			}
		})
	}
}

// TestMacOSDailyGoVersionScript runs the real Go version step: a toolchain line writes the
// version, and a go.mod without one fails the step instead of using the runner's Go.
func TestMacOSDailyGoVersionScript(t *testing.T) {
	script := macosDailyStepRun(t, macosDailyMacOSJob, 1)
	cases := []struct {
		name    string
		gomod   string
		wantRC  int
		wantOut string
	}{
		{"toolchain line present", "module x\n\ngo 1.26.0\n\ntoolchain go1.27.3\n", 0, "version=1.27.3\n"},
		{"toolchain line missing", "module x\n\ngo 1.26.0\n", 1, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(c.gomod), 0o644); err != nil {
				t.Fatal(err)
			}
			outPath := filepath.Join(dir, "github-output")
			if err := os.WriteFile(outPath, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", script)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GITHUB_OUTPUT=" + outPath}
			output, err := cmd.CombinedOutput()
			rc := 0
			switch e := err.(type) {
			case nil:
			case *exec.ExitError:
				rc = e.ExitCode()
			default:
				t.Fatalf("run the version step: %v", err)
			}
			if rc != c.wantRC {
				t.Fatalf("exit %d, want %d; output:\n%s", rc, c.wantRC, output)
			}
			got, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.wantOut {
				t.Errorf("$GITHUB_OUTPUT %q, want %q", got, c.wantOut)
			}
		})
	}
}
