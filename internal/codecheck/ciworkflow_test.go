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
		With            map[string]string `yaml:"with"`              // the action's inputs
	} `yaml:"steps"` // in order
}

// ciWorkflowEntry is one matrix entry: a ci.sh job on a runner.
type ciWorkflowEntry struct {
	Job     string `yaml:"job"`     // the ci.sh job name
	OS      string `yaml:"os"`      // the runner label runs-on reads
	Minutes int    `yaml:"minutes"` // its time limit
}

// The two runners an entry may name, and the jobs of the macos-latest entries: none since
// 2026-12-09, when macOS moved to CircleCI for release tags only (.circleci/config.yml;
// scripts/ci_test.sh's mac_jobs says the same).
const (
	ciLinux = "ubuntu-latest"
	ciMac   = "macos-latest"
)

var ciMacJobs []string // nil: no macos-latest entry

const ciWorkflowPath = "../../.github/workflows/ci.yml"

var ciUsesRE = regexp.MustCompile(`^(actions/(checkout|setup-go)|codecov/codecov-action)@[0-9a-f]{40}$`)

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
	if len(w.Jobs) != 1 {
		t.Fatalf("jobs: %d, want one (the matrix job)", len(w.Jobs))
	}
	for id, j := range w.Jobs {
		for _, p := range checkCIJob(t, id, j) {
			t.Error(p)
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
	if len(w.Jobs) != 1 {
		t.Fatalf("jobs: %d, want one (the matrix job)", len(w.Jobs))
	}
	for id, j := range w.Jobs {
		if p := checkCIJob(t, id, j); len(p) != 0 {
			t.Fatalf("positive control: the workflow itself fails: %q", p)
		}
		if len(j.Steps) == 0 {
			t.Fatalf("job %s: no steps to plant on", id)
		}
		for i, s := range j.Steps {
			codecov := strings.HasPrefix(s.Uses, "codecov/codecov-action@")
			for _, key := range []string{"if", "continue-on-error"} {
				t.Run(fmt.Sprintf("step%d/%s", i, key), func(t *testing.T) {
					m := j
					m.Steps = append(m.Steps[:0:0], j.Steps...)
					switch {
					case key == "if" && codecov:
						m.Steps[i].If = "true"
					case key == "if":
						m.Steps[i].If = "matrix.job == 'lint'"
					case codecov:
						m.Steps[i].ContinueOnError = false
					default:
						m.Steps[i].ContinueOnError = true
					}
					if p := checkCIJob(t, id, m); len(p) == 0 {
						t.Errorf("step %d (%q): %s planted and the check passed", i, s.Name, key)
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
	var got, mac []string
	seen := map[[2]string]bool{}
	limit, gotests := ciGoTestTimeout(t), 0
	for _, e := range j.Strategy.Matrix.Include {
		switch e.OS {
		case ciLinux:
			got = append(got, e.Job)
		case ciMac:
			mac = append(mac, e.Job)
		default:
			bad("job %s: matrix entry %q has os %q, want %s or %s", id, e.Job, e.OS, ciLinux, ciMac)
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
	if want := strings.Fields(string(out)); len(want) == 0 || !reflect.DeepEqual(got, want) {
		bad("job %s: the %s entries are %q, want `ci.sh --jobs`: %q", id, ciLinux, got, want)
	}
	if len(mac) != len(ciMacJobs) || (len(mac) > 0 && !reflect.DeepEqual(mac, ciMacJobs)) {
		bad("job %s: the %s entries are %q, want exactly %q", id, ciMac, mac, ciMacJobs)
	}
	gover, setup, runs, upload := "", 0, 0, 0
	for i, s := range j.Steps {
		// Only the codecov upload step may carry either key: a skipped or failure-tolerant
		// ci.sh, setup-go or checkout step would report a red suite green.
		if !strings.HasPrefix(s.Uses, "codecov/codecov-action@") && (s.If != "" || s.ContinueOnError) {
			bad("step %d (%q): if %q, continue-on-error %v, want neither on any step but the codecov upload", i, s.Name, s.If, s.ContinueOnError)
		}
		switch {
		case s.Uses != "":
			if !ciUsesRE.MatchString(s.Uses) {
				bad("step %d: uses %q, want actions/checkout, actions/setup-go or codecov/codecov-action at a 40-hex SHA", i, s.Uses)
			}
			if strings.HasPrefix(s.Uses, "codecov/codecov-action@") {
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
		case s.Run == "bash scripts/ci.sh ${{ matrix.job }}":
			runs++
			if setup == 0 {
				bad("step %d: ci.sh runs before setup-go has installed the toolchain", i)
			}
		default:
			bad("step %d (%q): neither an action, the toolchain step nor bash scripts/ci.sh ${{ matrix.job }}", i, s.Name)
		}
	}
	if upload != 1 {
		bad("job %s: %d codecov upload steps, want one", id, upload)
	}
	if setup != 1 || runs != 1 {
		bad("job %s: %d setup-go steps and %d ci.sh steps, want one each", id, setup, runs)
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
	if len(w.Jobs) != 1 {
		t.Fatalf("jobs: %d, want one (the matrix job)", len(w.Jobs))
	}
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
	}
	for id, j := range w.Jobs {
		if p := checkCIJob(t, id, j); len(p) != 0 {
			t.Fatalf("positive control: the workflow itself fails: %q", p)
		}
		for _, m := range mutants {
			t.Run(m.name, func(t *testing.T) {
				c := j
				c.Strategy.Matrix.Include = append([]ciWorkflowEntry(nil), j.Strategy.Matrix.Include...)
				c.Steps = append(c.Steps[:0:0], j.Steps...)
				m.do(&c)
				if p := checkCIJob(t, id, c); len(p) == 0 {
					t.Errorf("%s planted and the check passed", m.name)
				}
			})
		}
	}
}
