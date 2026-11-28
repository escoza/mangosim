package codecheck

// The public workflow, .github/workflows/ci.yml, read through a real YAML
// parser: a file GitHub cannot parse runs no job at all, which no line-wise
// check of scripts/ci_test.sh can see. Every key the workflow may hold is a
// field below (KnownFields), and the checks read the parsed tree: the
// triggers, the read-only token, the cancelling concurrency group, one job
// on ubuntu-latest whose matrix is exactly `bash scripts/ci.sh --jobs`, each
// entry with its own time limit, actions pinned by a 40-hex SHA, and a
// setup-go that installs the version the toolchain step wrote.

import (
	"bytes"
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
	RunsOn         string `yaml:"runs-on"`         // the runner label
	TimeoutMinutes string `yaml:"timeout-minutes"` // the job's time limit, an expression
	Strategy       struct {
		FailFast *bool `yaml:"fail-fast"` // nil when absent, which GitHub reads as true
		Matrix   struct {
			Include []struct {
				Job     string `yaml:"job"`     // the ci.sh job name
				Minutes int    `yaml:"minutes"` // its time limit
			} `yaml:"include"` // one entry per job
		} `yaml:"matrix"` // the job table
	} `yaml:"strategy"` // the matrix
	Steps []struct {
		Name string            `yaml:"name"` // the display name
		ID   string            `yaml:"id"`   // the id later steps read outputs by
		Uses string            `yaml:"uses"` // an action, owner/repo@ref
		Run  string            `yaml:"run"`  // a shell line
		With map[string]string `yaml:"with"` // the action's inputs
	} `yaml:"steps"` // in order
}

const ciWorkflowPath = "../../.github/workflows/ci.yml"

var ciUsesRE = regexp.MustCompile(`^actions/(checkout|setup-go)@[0-9a-f]{40}$`)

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

// ciIsGoTestJob reports whether a ci.sh job runs go test with -timeout: test,
// test-host and test-cmd-<k>.
func ciIsGoTestJob(job string) bool { return job == "test" || strings.HasPrefix(job, "test-") }

// TestCIWorkflow parses the workflow and checks the parsed tree.
func TestCIWorkflow(t *testing.T) {
	b, err := os.ReadFile(ciWorkflowPath)
	if err != nil {
		t.Fatal(err)
	}
	var w ciWorkflow
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&w); err != nil {
		t.Fatalf("%s does not parse as the workflow (GitHub would run no job): %v", ciWorkflowPath, err)
	}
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
		checkCIJob(t, id, j)
	}
}

func checkCIJob(t *testing.T, id string, j ciWorkflowJob) {
	t.Helper()
	if j.RunsOn != "ubuntu-latest" {
		t.Errorf("job %s: runs-on %q, want ubuntu-latest", id, j.RunsOn)
	}
	if j.TimeoutMinutes != "${{ matrix.minutes }}" {
		t.Errorf("job %s: timeout-minutes %q, want ${{ matrix.minutes }}", id, j.TimeoutMinutes)
	}
	if j.Strategy.FailFast == nil || *j.Strategy.FailFast {
		t.Errorf("job %s: fail-fast must be false, so one red job does not cancel the others", id)
	}
	out, err := exec.Command("bash", filepath.Join("..", "..", "scripts", "ci.sh"), "--jobs").Output()
	if err != nil {
		t.Fatalf("bash scripts/ci.sh --jobs: %v", err)
	}
	var got []string
	limit, gotests := ciGoTestTimeout(t), 0
	for _, e := range j.Strategy.Matrix.Include {
		got = append(got, e.Job)
		if e.Minutes <= 0 {
			t.Errorf("job %s: matrix entry %q has minutes %d, want a positive limit", id, e.Job, e.Minutes)
		}
		// Over go test's -timeout, so that go test's goroutine dump comes before the
		// runner kills the job.
		if ciIsGoTestJob(e.Job) {
			gotests++
			if e.Minutes <= limit {
				t.Errorf("job %s: matrix entry %q has minutes %d, want more than go test -timeout %dm", id, e.Job, e.Minutes, limit)
			}
		}
	}
	if gotests == 0 {
		t.Errorf("job %s: the matrix holds no go test job (test, test-<name>)", id)
	}
	if want := strings.Fields(string(out)); len(want) == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("job %s: the matrix is %q, want `ci.sh --jobs`: %q", id, got, want)
	}
	gover, setup, runs := "", 0, 0
	for i, s := range j.Steps {
		switch {
		case s.Uses != "":
			if !ciUsesRE.MatchString(s.Uses) {
				t.Errorf("step %d: uses %q, want actions/checkout or actions/setup-go at a 40-hex SHA", i, s.Uses)
			}
			if i == 0 && !strings.HasPrefix(s.Uses, "actions/checkout@") {
				t.Errorf("step 0: uses %q, want the checkout first", s.Uses)
			}
			if strings.HasPrefix(s.Uses, "actions/setup-go@") {
				setup++
				if gover == "" || s.With["go-version"] != "${{ steps."+gover+".outputs.version }}" {
					t.Errorf("step %d: setup-go's go-version %q is not the output of an earlier toolchain step (id %q)", i, s.With["go-version"], gover)
				}
			}
		case strings.Contains(s.Run, "$GITHUB_OUTPUT"):
			gover = s.ID
		case s.Run == "bash scripts/ci.sh ${{ matrix.job }}":
			runs++
			if setup == 0 {
				t.Errorf("step %d: ci.sh runs before setup-go has installed the toolchain", i)
			}
		default:
			t.Errorf("step %d (%q): neither an action, the toolchain step nor bash scripts/ci.sh ${{ matrix.job }}", i, s.Name)
		}
	}
	if setup != 1 || runs != 1 {
		t.Errorf("job %s: %d setup-go steps and %d ci.sh steps, want one each", id, setup, runs)
	}
}
